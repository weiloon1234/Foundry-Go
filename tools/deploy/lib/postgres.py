"""Dedicated, journaled PostgreSQL and shared host-local certificate ownership."""
from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import secrets
import stat
import uuid

from host import Host
from contracts import (DeployError, HOST_PATHS, POSTGRES_PORT, check_path, instance_paths,
                       marker, read_json, require, unfinished_write)
import packages
import capacity

# Bounds how much recent data a lost server can take with it. Spelled as PostgreSQL reports it.
ARCHIVE_TIMEOUT = "1min"

ROOTS = "/etc/ssl/certs/ca-certificates.crt"
SOCKET = "/run/foundry/postgresql"
CLUSTER_HOME = "/var/lib/foundry/postgresql"
TEMPLATES = Path(__file__).resolve().parents[1] / "server/templates"
DPKG_HOOK_PATH = "/usr/local/sbin/foundry-postgresql-dpkg-hook"
DPKG_HOOK_APT_CONF = "/etc/apt/apt.conf.d/99foundry-postgresql"
DPKG_HOOK_STATE_DIR = "/run/foundry-postgresql-dpkg"
DPKG_HOOK_TIMEOUT = "10s"
DPKG_HOOK_KILL_AFTER = "2s"
DPKG_HOOK_MODE = 0o755
DPKG_HOOK_APT_MODE = 0o644
DPKG_HOOK_MARKER = b"#!/bin/sh\n# Foundry-owned PostgreSQL dpkg hook\n"
DPKG_HOOK_APT_MARKER = b"// Foundry-owned PostgreSQL package-upgrade restore hook\n"
DPKG_HOOK_UNIT_PATTERN = re.compile(r"postgresql@(?:16|18)-foundry\.service")


def cluster_owner() -> str:
    """The OS and peer database identity of the dedicated Foundry cluster."""
    return "foundry-postgres"

def _directory(host, path, mode=0o700, owner="root", group="root"):
    check_path(path, "directory")
    path.mkdir(parents=True, exist_ok=True, mode=mode)
    if host.paths.root == Path("/"):
        host.run(["chown", owner + ":" + group, str(path)])
    os.chmod(path, mode)


def _private(host, name):
    directory = host.paths.p(HOST_PATHS["private"])
    host.check_control_directory(directory)
    return check_path(directory / name, "file")


def _read_private(host, path):
    if not path.exists():
        return None
    info = path.stat()
    require(not info.st_mode & 0o077 and (info.st_uid == 0 or host.paths.root != Path("/")),
            "postgres_ownership", "Shared-service journals must be root-owned and private.")
    return read_json(path)


def _write_private(host, path, value):
    _directory(host, path.parent)
    host.owned_write(path, json.dumps(value, sort_keys=True) + "\n", mode=0o600)


def _openssl_publish(host, command, path, mode):
    temporary = check_path(path.with_name("." + path.name + ".pending"), "file")
    host.run(command + ["-out", str(temporary)], timeout=60)
    host.owned_write(path, temporary.read_bytes(), mode=mode)
    temporary.unlink()


def prepare_tls(host: Host, registry: dict) -> dict:
    """Install the host CA source; only authenticated service probes verify trust."""
    missing = [name for name, binary in (("openssl", "/usr/bin/openssl"), ("ca-certificates", "/usr/sbin/update-ca-certificates"))
               if not host.paths.p(binary).is_file()]
    if missing:
        packages.install_missing(host, missing)
    directory = host.paths.p(HOST_PATHS["pki"])
    journal_path = _private(host, "tls.json")
    journal = _read_private(host, journal_path)
    if journal is None:
        require(not directory.exists() or not any(directory.iterdir()), "tls_ownership",
                "An unclaimed Foundry PKI directory already exists.")
        journal = {"host_id": registry["host_id"], "phase": "creating", "source_installed": False,
                   "trust_verified": False, "trust_probes": [], "refresh_pending": False}
        _write_private(host, journal_path, journal)
    require(journal.get("host_id") == registry["host_id"], "tls_ownership", "Foundry CA host identity mismatch.")
    _directory(host, directory)
    ca, ca_key = directory / "ca.crt", directory / "ca.key"
    cert, key = directory / "localhost.crt", directory / "localhost.key"
    for path in (ca, ca_key, cert, key):
        check_path(path, "file")
    # Private staging permits resuming a key-only interruption without changing
    # any authority already published to services or the system trust store.
    if not ca_key.exists():
        require(not ca.exists() and not journal["source_installed"], "tls_partial", "Restore the missing Foundry CA key.")
        _openssl_publish(host, ["openssl", "genpkey", "-algorithm", "RSA", "-pkeyopt", "rsa_keygen_bits:3072"], ca_key, 0o600)
    if not ca.exists():
        require(not journal["source_installed"], "tls_partial", "Restore the missing published Foundry CA.")
        _openssl_publish(host, ["openssl", "req", "-x509", "-new", "-key", str(ca_key), "-sha256", "-days", "3650",
                  "-subj", "/CN=Foundry " + registry["host_id"],
                  "-addext", "basicConstraints=critical,CA:TRUE,pathlen:0",
                  "-addext", "keyUsage=critical,keyCertSign,cRLSign"], ca, 0o644)
    if not key.exists():
        require(not cert.exists() and not journal["source_installed"], "tls_partial", "Restore the missing Foundry server key.")
        _openssl_publish(host, ["openssl", "genpkey", "-algorithm", "RSA", "-pkeyopt", "rsa_keygen_bits:3072"], key, 0o600)
    if not cert.exists():
        require(not journal["source_installed"], "tls_partial", "Restore the missing published Foundry server certificate.")
        csr, ext = directory / "localhost.csr", directory / "localhost.ext"
        host.owned_write(ext, "subjectAltName=DNS:localhost,IP:127.0.0.1,IP:::1\nextendedKeyUsage=serverAuth\n", mode=0o600)
        host.run(["openssl", "req", "-new", "-key", str(key), "-out", str(csr), "-subj", "/CN=localhost"], timeout=60)
        _openssl_publish(host, ["openssl", "x509", "-req", "-in", str(csr), "-CA", str(ca), "-CAkey", str(ca_key),
                  "-set_serial", "0x" + secrets.token_hex(16), "-days", "3650", "-sha256", "-extfile", str(ext)], cert, 0o644)
        csr.unlink(missing_ok=True)
        ext.unlink(missing_ok=True)
    for path in (ca_key, key):
        require(not path.stat().st_mode & 0o077, "tls_ownership", "Foundry signing keys must remain private.")
    for certificate, private_key in ((ca, ca_key), (cert, key)):
        public = host.run(["openssl", "x509", "-in", str(certificate), "-pubkey", "-noout"]).stdout
        expected_public = host.run(["openssl", "pkey", "-in", str(private_key), "-pubout"]).stdout
        require(public == expected_public, "tls_partial", "Foundry certificate and private key do not match.")
    host.run(["openssl", "verify", "-CAfile", str(ca), "-verify_hostname", "localhost", str(cert)])
    host.run(["openssl", "x509", "-checkend", "2592000", "-noout", "-in", str(cert)])
    trust = check_path(host.paths.p(f"/usr/local/share/ca-certificates/foundry-{registry['host_id']}.crt"), "file")
    require(not trust.exists() or trust.read_bytes() == ca.read_bytes(), "tls_ownership", "Foundry trust source conflicts with an existing authority.")
    host.owned_write(trust, ca.read_bytes())
    journal.update(phase="source_installed", source_installed=True, refresh_pending=True, trust_verified=False)
    _write_private(host, journal_path, journal)
    registry.setdefault("shared", {})["tls"] = {key: journal[key] for key in ("source_installed", "trust_verified", "trust_probes", "refresh_pending")}
    host.journal(registry)
    # An equal source file does not prove update-ca-certificates finished.
    # Always refreshing also repairs a removed/rebuilt system bundle on retry.
    host.run(["update-ca-certificates"], timeout=120)
    host.run(["openssl", "verify", "-CAfile", str(host.paths.p(ROOTS)), "-verify_hostname", "localhost", str(cert)])
    journal["refresh_pending"] = False
    _write_private(host, journal_path, journal)
    registry["shared"]["tls"]["refresh_pending"] = False
    host.journal(registry)
    return {"ca": ca, "cert": cert, "key": key}


def record_trust_probe(host: Host, registry: dict, service: str) -> None:
    require(service in {"postgresql", "redis"}, "tls_probe", "Unknown Foundry TLS service.")
    path = _private(host, "tls.json")
    journal = _read_private(host, path)
    require(journal and journal.get("host_id") == registry["host_id"] and journal.get("source_installed") and not journal.get("refresh_pending"),
            "tls_ownership", "CA source must be installed before recording verified trust.")
    journal["trust_probes"] = sorted(set(journal["trust_probes"]) | {service})
    journal["trust_verified"] = journal["trust_probes"] == ["postgresql", "redis"]
    journal["phase"] = "trust_verified" if journal["trust_verified"] else "source_installed"
    _write_private(host, path, journal)
    registry["shared"]["tls"] = {key: journal[key] for key in ("source_installed", "trust_verified", "trust_probes", "refresh_pending")}
    host.journal(registry)


def _major(host):
    return packages.ubuntu_major(host)


def _listeners(host, address=None):
    """Return the listening TCP ports, of one local address when it is given."""
    result = host.run(["ss", "-Hltn"])
    ports = set()
    for line in result.stdout.splitlines():
        columns = line.split()
        match = re.search(r"^(.*):([0-9]+)$", columns[3]) if len(columns) >= 4 else None
        require(match is not None, "postgres_uninspectable", "Cannot inspect listening ports safely.")
        if address is None or match[1].strip("[]") == address:
            ports.add(int(match[2]))
    return ports


def _inventory(host):
    if not host.paths.p("/usr/bin/pg_lsclusters").exists():
        if host.paths.p("/etc/postgresql").exists():
            require(packages.inspect(host).get("state") == "resume", "postgres_uninspectable",
                    "PostgreSQL metadata exists without its cluster inspection tool or an owned package transaction.")
        return []
    result = host.run(["pg_lsclusters", "--no-header"])
    rows = []
    for line in result.stdout.splitlines():
        cells = line.split()
        require(len(cells) >= 7 and cells[0].isdigit() and cells[2].isdigit(), "postgres_uninspectable", "Cannot inspect PostgreSQL cluster inventory.")
        rows.append({"major": int(cells[0]), "cluster": cells[1], "port": int(cells[2]),
                     "status": cells[3], "owner": cells[4], "data_path": cells[5]})
    return rows


def _allocation(major, port, token, limits):
    return {"owner": "foundry", "cluster": "foundry", "major": major, "version": major,
            "port": port, "socket_directory": SOCKET, "unit": f"postgresql@{major}-foundry.service",
            "config_path": f"/etc/postgresql/{major}/foundry", "data_path": f"{CLUSTER_HOME}/{major}/foundry",
            "cluster_owner": cluster_owner(),
            "ownership_token": token, "capacity": dict(limits), "archive_command": "", "archive_timeout": ARCHIVE_TIMEOUT}


def _allocation_valid(value):
    if (not isinstance(value, dict) or value.get("major") not in (16, 18) or type(value.get("port")) is not int
            or not POSTGRES_PORT <= value["port"] <= POSTGRES_PORT + 99 or not value.get("ownership_token") or not capacity.postgres_valid(value.get("capacity"))):
        return False
    if "archive_timeout" in value and value["archive_timeout"] != ARCHIVE_TIMEOUT:
        return False
    expected = _allocation(value["major"], value["port"], value["ownership_token"], value["capacity"])
    return all(value.get(key) == expected[key] for key in ("owner", "cluster", "unit", "socket_directory", "config_path", "data_path", "capacity", "cluster_owner"))


def _cluster_journal(host, registry):
    value = _read_private(host, _private(host, "postgres-cluster.json"))
    if value is not None:
        require(isinstance(value, dict) and value.get("host_id") == registry["host_id"] and _allocation_valid(value.get("allocation", {})),
                "postgres_ownership", "PostgreSQL preparation journal identity mismatch.")
        require(value.get("phase") in {"reserved", "creating", "recreating", "configuring", "starting", "ready"},
                "postgres_ownership", "Unknown PostgreSQL preparation phase.")
    return value


def _save_cluster(host, value):
    _write_private(host, _private(host, "postgres-cluster.json"), value)


def _owner_path(host, allocation):
    return check_path(host.paths.p(allocation["config_path"]) / "foundry-owner.json", "file")


def _initial_creation(journal):
    return (journal is not None and journal["phase"] in {"creating", "recreating"}
            and journal.get("creation_intent") is True and journal.get("start_attempted") is False
            and journal.get("start_succeeded") is False and journal["allocation"].get("state") != "ready")


def inspect(host: Host, registry: dict, *, capacity_target=None) -> dict:
    """Read metadata first; only an explicitly owned cluster permits peer access."""
    major = _major(host)
    journal = _cluster_journal(host, registry)
    owned = registry.get("shared", {}).get("postgresql", {})
    if owned:
        require(_allocation_valid(owned) and owned["major"] == major, "postgres_ownership",
                "Foundry cluster allocation changed; an OS/major upgrade requires a migration plan.")
        require(journal and all(journal["allocation"].get(key) == owned.get(key)
                               for key in ("ownership_token", "major", "port", "config_path", "data_path", "socket_directory", "capacity", "archive_mode")),
                "postgres_ownership", "Foundry cluster has no matching private creation journal.")
        rehearsal = bool(registry["instances"]) and all(entry.get("recovered_from", {}).get("mode") == "rehearsal"
                                                         for entry in registry["instances"].values())
        require(owned.get("archive_mode", "on") == ("off" if rehearsal else "on")
                and (not rehearsal or not owned.get("archive_command")),
                "postgres_ownership", "Only a rehearsal may disable archiving; a rehearsal cannot archive WAL.")
    elif journal:
        owned = journal["allocation"]
    # pg_lsclusters itself can fail on a half-written postgresql.conf. Only the
    # private never-started creation intent permits filesystem-based recovery.
    clusters = [] if _initial_creation(journal) else _inventory(host)
    foundry = [item for item in clusters if item["cluster"] == "foundry"]
    configuration = host.paths.p(f"/etc/postgresql/{major}/foundry")
    data = host.paths.p(f"{CLUSTER_HOME}/{major}/foundry")
    check_path(configuration, "directory")
    check_path(data, "directory")
    unit = f"postgresql@{major}-foundry.service"
    unit_path = check_path(host.paths.p("/etc/systemd/system/" + unit), "file")
    override = host.paths.p("/etc/systemd/system/" + unit + ".d")
    require(not override.exists() and not override.is_symlink(), "postgres_ownership",
            "An unclaimed override for the Foundry cluster unit exists.")
    if unit_path.exists():
        require(owned and journal["phase"] in {"configuring", "starting", "ready"}
                and unit_path.read_text() == _unit(owned), "postgres_ownership",
                "The Foundry PostgreSQL unit differs from its journaled ownership.")
    if not owned:
        require(not foundry and not configuration.exists() and not data.exists(), "postgres_ownership",
                "An unclaimed Foundry cluster or directory already exists.")
        require(not check_path(host.paths.p(f"/var/log/postgresql/postgresql-{major}-foundry.log"), "file").exists(),
                "postgres_ownership", "An unclaimed Foundry PostgreSQL log exists.")
        require(not host.paths.p(SOCKET).exists(),
                "postgres_ownership", "An unclaimed Foundry PostgreSQL runtime path exists.")
        from listeners import reserved_wildcard_ports
        ports = _listeners(host) | {item["port"] for item in clusters} | reserved_wildcard_ports(host, registry)
        port = next((number for number in range(POSTGRES_PORT, POSTGRES_PORT + 100) if number not in ports), None)
        require(port is not None, "postgres_ports_exhausted", "No free port in the Foundry PostgreSQL range.")
        return {"state": "absent", "major": major, "port": port, "cluster": "foundry", "owner": "foundry"}
    require(len(foundry) <= 1, "postgres_ownership", "Unexpected additional Foundry-named clusters.")
    if _initial_creation(journal):
        require(all(path == configuration for path in host.paths.p("/etc/postgresql").glob("*/foundry")),
                "postgres_ownership", "Unexpected additional Foundry-named clusters.")
    if foundry:
        row = foundry[0]
        require(row["major"] == major and row["port"] == owned["port"] and row["data_path"] == owned["data_path"]
                and row["owner"] == cluster_owner(), "postgres_ownership", "Foundry cluster metadata does not match its reservation.")
    owner_path = _owner_path(host, owned)
    if owner_path.exists():
        require(read_json(owner_path) == {"host_id": registry["host_id"], "ownership_token": owned["ownership_token"]},
                "postgres_ownership", "Foundry cluster ownership marker changed.")
    elif journal["phase"] not in {"reserved", "creating", "recreating"}:
        raise DeployError("postgres_ownership", "The claimed PostgreSQL cluster ownership marker is missing.")
    if owned.get("state") == "ready":
        require(foundry and (foundry[0]["status"] == "online" or capacity_target is not None) and owner_path.exists() and unit_path.exists(), "postgres_unavailable",
                "The ready Foundry cluster is unavailable; reconcile its recorded allocation.")
        if capacity_target is None:
            _verify_settings(host, registry)
        configuration = host.paths.p(owned["config_path"]) / "conf.d/foundry.conf"
        allowed = [_configuration(owned)]
        if capacity_target is not None:
            require(capacity.postgres_valid(capacity_target), "postgres_ownership", "Invalid capacity transition.")
            allowed.append(_configuration(dict(owned, capacity=capacity_target)))
        transition = journal.get("archive_transition", {})
        if transition.get("phase") == "publishing" and transition.get("old") == owned.get("archive_command", ""):
            allowed.append(_configuration(dict(owned, archive_command=transition["new"])))
            allowed.append(_configuration(dict(owned, archive_command=transition["new"], archive_timeout=ARCHIVE_TIMEOUT)))
        require(check_path(configuration, "file").read_text() in allowed,
                "postgres_configuration_drift", "Foundry cluster settings changed outside a shared-service plan.")
        hba = check_path(host.paths.p(owned["config_path"]) / "pg_hba.conf", "file")
        publication = journal.get("hba", {})
        allowed_hba = [publication.get("new")]
        if publication.get("phase") == "publishing":
            allowed_hba.append(publication.get("old"))
        require(hba.read_text() in allowed_hba,
                "postgres_hba_conflict", "Foundry HBA changed outside its publication journal.")
        return dict(owned)
    return dict(owned, state="preparing", phase=journal["phase"])


def cluster_settings(host: Host, registry: dict) -> dict:
    """Return the single allocated cluster's public paths and durability settings."""
    cluster = _cluster(registry)
    return dict(cluster, capacity=dict(cluster["capacity"]), ssl="on", password_encryption="scram-sha-256",
                fsync="on", full_page_writes="on", synchronous_commit="on",
                archive_mode=cluster.get("archive_mode", "on"), wal_level="replica")


def _configuration(allocation):
    values = {"port": str(allocation["port"]), "listen_addresses": "'127.0.0.1,::1'",
              "unix_socket_directories": _sql(SOCKET),
              "external_pid_file": _sql(SOCKET + "/postmaster.pid"), "password_encryption": "'scram-sha-256'", "ssl": "on",
              "ssl_cert_file": _sql(allocation["config_path"] + "/foundry.crt"),
              "ssl_key_file": _sql(allocation["config_path"] + "/foundry.key"),
              "fsync": "on", "full_page_writes": "on", "synchronous_commit": "on", "wal_level": "replica",
              "archive_mode": allocation.get("archive_mode", "on"), "archive_command": _sql(allocation.get("archive_command", "").replace("\\", "\\\\"))}
    if "archive_timeout" in allocation:
        values["archive_timeout"] = _sql(allocation["archive_timeout"])
    # Sorted: the registry persists sorted JSON, so in-memory order must not decide the bytes.
    for key, value in sorted(allocation["capacity"].items()):
        if key != "budget_mib":
            values[key] = str(value) if isinstance(value, int) else _sql(value)
    return "# Foundry-owned cluster settings\n" + "".join(f"{key} = {value}\n" for key, value in values.items())


def _hba(registry):
    lines = ["# Foundry-owned exact database/role pairs", f'local all "{cluster_owner()}" peer', "local all all reject"]
    for entry in sorted(registry.get("instances", {}).values(), key=lambda item: item["profile"]["instance_id"]):
        expected = "f_" + uuid.UUID(entry["profile"]["instance_id"]).hex
        allocation = entry["allocations"]
        require(allocation["database"] == expected and allocation.get("database_role", expected) == expected,
                "postgres_ownership", "Instance database and role must match the UUID allocation.")
        lines.extend(f"hostssl {expected} {expected} {address} scram-sha-256" for address in ("127.0.0.1/32", "::1/128"))
    lines.extend(["hostnossl all all 127.0.0.1/32 reject", "hostnossl all all ::1/128 reject",
                  "host all all 0.0.0.0/0 reject", "host all all ::/0 reject"])
    return "\n".join(lines) + "\n"


def _hba_needs_publication(previous, content, current):
    return previous.get("phase") != "published" or content != current


def hba_reload_required(host, registry):
    cluster = registry["shared"]["postgresql"]
    journal = _cluster_journal(host, registry)
    path = check_path(host.paths.p(cluster["config_path"]) / "pg_hba.conf", "file")
    current = path.read_text() if path.exists() else None
    return _hba_needs_publication((journal or {}).get("hba", {}), _hba(registry), current)


def _publish_hba(host, registry, *, running):
    cluster = registry["shared"]["postgresql"]
    journal = _cluster_journal(host, registry)
    path = check_path(host.paths.p(cluster["config_path"]) / "pg_hba.conf", "file")
    content = _hba(registry)
    current = path.read_text() if path.exists() else None
    previous = journal.get("hba", {})
    if previous:
        allowed = [previous.get("new")]
        if previous.get("phase") == "publishing":
            allowed.append(previous.get("old"))
        require(current in allowed, "postgres_hba_conflict", "Foundry HBA differs from its recorded publication.")
    elif running:
        raise DeployError("postgres_hba_conflict", "Running Foundry HBA has no publication journal.")
    if not _hba_needs_publication(previous, content, current):
        if running:
            errors = _psql(host, registry, "SELECT count(*) FROM pg_hba_file_rules WHERE error IS NOT NULL;")
            require(_text(errors) == "0", "postgres_hba_invalid", "Foundry HBA syntax validation failed.")
        return
    journal["hba"] = {"old": current, "new": content, "phase": "publishing"}
    _save_cluster(host, journal)
    host.owned_write(path, content, mode=0o640, owner=cluster_owner(), group=cluster_owner())
    if running:
        errors = _psql(host, registry, "SELECT count(*) FROM pg_hba_file_rules WHERE error IS NOT NULL;")
        require(_text(errors) == "0", "postgres_hba_invalid", "Foundry HBA syntax validation failed; reload withheld.")
        host.run(["pg_ctlcluster", str(cluster["major"]), "foundry", "reload"])
    journal["hba"]["phase"] = "published"
    _save_cluster(host, journal)


def _verify_settings(host, registry):
    cluster = _cluster(registry)
    cache = ", 'effective_cache_size', current_setting('effective_cache_size')" if "effective_cache_size" in cluster["capacity"] else ""
    timeout = ", 'archive_timeout', current_setting('archive_timeout')" if "archive_timeout" in cluster else ""
    observed = json.loads(_psql(host, registry, "SELECT json_build_object("
        "'port', current_setting('port'), 'socket', current_setting('unix_socket_directories'),"
        "'ssl', current_setting('ssl'), 'checksums', current_setting('data_checksums'),"
        "'encoding', current_setting('server_encoding'), 'password', current_setting('password_encryption'),"
        "'fsync', current_setting('fsync'), 'full_page_writes', current_setting('full_page_writes'),"
        "'synchronous_commit', current_setting('synchronous_commit'), 'listen', current_setting('listen_addresses'),"
        "'data', current_setting('data_directory'), 'config', current_setting('config_file'),"
        "'hba', current_setting('hba_file'), 'cert', current_setting('ssl_cert_file'),"
        "'key', current_setting('ssl_key_file'), 'archive_mode', current_setting('archive_mode'),"
        "'archive_command', current_setting('archive_command'), 'wal_level', current_setting('wal_level'),"
        "'max_connections', current_setting('max_connections'), 'shared_buffers', current_setting('shared_buffers'),"
        "'work_mem', current_setting('work_mem'), 'maintenance_work_mem', current_setting('maintenance_work_mem')" + cache + timeout + "); ").stdout)
    expected = {"port": str(cluster["port"]), "socket": SOCKET, "ssl": "on", "checksums": "on", "encoding": "UTF8",
                "password": "scram-sha-256", "fsync": "on", "full_page_writes": "on", "synchronous_commit": "on",
                "listen": "127.0.0.1,::1", "data": cluster["data_path"], "config": cluster["config_path"] + "/postgresql.conf",
                "hba": cluster["config_path"] + "/pg_hba.conf", "cert": cluster["config_path"] + "/foundry.crt",
                "key": cluster["config_path"] + "/foundry.key", "archive_mode": cluster.get("archive_mode", "on"), "wal_level": "replica"}
    if "archive_timeout" in cluster:
        expected["archive_timeout"] = ARCHIVE_TIMEOUT
    expected.update({key: str(value) for key, value in cluster["capacity"].items() if key != "budget_mib"})
    commands = [cluster.get("archive_command", "")]
    pending = _cluster_journal(host, registry).get("archive_transition", {})
    if pending.get("phase") == "publishing" and pending.get("old") == commands[0]:
        commands.append(pending["new"])
    if expected["archive_mode"] == "off":
        # PostgreSQL reports this placeholder in place of the command while archiving is off.
        commands = ["(disabled)"]
    require(observed.pop("archive_command", None) in commands, "postgres_configuration_drift",
            "Foundry PostgreSQL archive command differs from its shared-service plan.")
    require(observed == expected, "postgres_configuration_drift", "Foundry PostgreSQL effective configuration differs from its ownership policy.")


def _archive_plan(cluster, plan):
    require(isinstance(plan, dict) and plan.get("owner") == "foundry" and plan.get("cluster") == "foundry"
            and plan.get("ownership_token") == cluster["ownership_token"]
            and isinstance(plan.get("archive_command"), str) and 0 < len(plan["archive_command"]) <= 4096
            and not any(character in plan["archive_command"] for character in "\r\n\x00"),
            "postgres_shared_plan", "Archive changes require an explicit plan for the allocated Foundry cluster.")
    return plan["archive_command"]


def _unit(allocation):
    content = (TEMPLATES / "foundry-postgresql.service").read_text()
    for key, value in {"OWNER": cluster_owner(), "MAJOR": str(allocation["major"]),
                       "PID_FILE": SOCKET + "/postmaster.pid"}.items():
        content = content.replace("@" + key + "@", value)
    return content


def dpkg_hook_script(unit: str, *, state_dir: str = DPKG_HOOK_STATE_DIR,
                     timeout: str = DPKG_HOOK_TIMEOUT, kill_after: str = DPKG_HOOK_KILL_AFTER,
                     owner_uid: int = 0) -> bytes:
    require(isinstance(unit, str) and DPKG_HOOK_UNIT_PATTERN.fullmatch(unit) is not None,
            "postgres_ownership", "Unexpected Foundry PostgreSQL unit for dpkg hook.")
    require(isinstance(state_dir, str) and state_dir.startswith("/")
            and not any(ch in state_dir for ch in "'\r\n\x00"),
            "postgres_ownership", "Invalid dpkg hook state directory.")
    require(isinstance(timeout, str) and re.fullmatch(r"[0-9]+s", timeout) is not None,
            "postgres_ownership", "Invalid dpkg hook timeout.")
    require(isinstance(kill_after, str) and re.fullmatch(r"[0-9]+s", kill_after) is not None,
            "postgres_ownership", "Invalid dpkg hook kill-after duration.")
    require(type(owner_uid) is int and owner_uid >= 0,
            "postgres_ownership", "Invalid dpkg hook owner UID.")
    raw = (TEMPLATES / "foundry-postgresql-dpkg-hook.sh").read_bytes()
    return (raw.replace(b"@UNIT@", unit.encode("ascii"))
            .replace(b"@STATE_DIR@", state_dir.encode("utf-8"))
            .replace(b"@TIMEOUT@", timeout.encode("ascii"))
            .replace(b"@KILL_AFTER@", kill_after.encode("ascii"))
            .replace(b"@OWNER_UID@", str(owner_uid).encode("ascii")))


def dpkg_hook_apt_config(*, hook_path: str = DPKG_HOOK_PATH) -> bytes:
    raw = (TEMPLATES / "foundry-postgresql-apt.conf").read_bytes()
    return raw.replace(b"@HOOK@", hook_path.encode("utf-8"))


def dpkg_hook_files(unit: str) -> dict[str, tuple[bytes, int]]:
    return {
        DPKG_HOOK_PATH: (dpkg_hook_script(unit), DPKG_HOOK_MODE),
        DPKG_HOOK_APT_CONF: (dpkg_hook_apt_config(), DPKG_HOOK_APT_MODE),
    }


def _classify_dpkg_hook_file(host: Host, target: str, expected_bytes: bytes,
                             expected_mode: int, ownership_marker: bytes) -> tuple[str, str | None]:
    path = host.paths.p(target)
    host.check_control_directory(path.parent)
    require(not path.is_symlink(), "postgres_hook_ownership",
            f"A foreign symlink exists at {target}; administrator review required.")
    check_path(path, "file")
    if not path.exists():
        return "missing", None
    info = path.stat()
    require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1
            and stat.S_IMODE(info.st_mode) == expected_mode
            and (info.st_uid == 0 or host.paths.root != Path("/")),
            "postgres_hook_ownership",
            f"A foreign or modified file exists at {target}; administrator review required.")
    actual = path.read_bytes()
    if actual == expected_bytes:
        return "identical", None
    require(actual.startswith(ownership_marker), "postgres_hook_ownership",
            f"A foreign file exists at {target}; administrator review required.")
    return "replace", hashlib.sha256(actual).hexdigest()


def _preflight_dpkg_hook(host: Host, unit: str) -> list[tuple[str, bytes, int, str, str | None]]:
    files = dpkg_hook_files(unit)
    markers = {DPKG_HOOK_PATH: DPKG_HOOK_MARKER, DPKG_HOOK_APT_CONF: DPKG_HOOK_APT_MARKER}
    plan = []
    for target, (expected_bytes, expected_mode) in files.items():
        state, current_sha = _classify_dpkg_hook_file(host, target, expected_bytes, expected_mode, markers[target])
        plan.append((target, expected_bytes, expected_mode, state, current_sha))
    return plan


def _dpkg_hook_unit(registry: dict | None) -> str | None:
    cluster = registry.get("shared", {}).get("postgresql") if isinstance(registry, dict) else None
    if not isinstance(cluster, dict) or cluster.get("state") != "ready" or not _allocation_valid(cluster):
        return None
    return cluster["unit"]


def dpkg_hook_migration(host: Host, registry: dict | None) -> dict | None:
    unit = _dpkg_hook_unit(registry)
    if not unit:
        return None
    plan = _preflight_dpkg_hook(host, unit)
    changes = []
    for target, _, _, state, current_sha in plan:
        if state == "missing":
            changes.append({"path": target, "action": "install"})
        elif state == "replace":
            changes.append({"path": target, "action": "replace", "from_sha256": current_sha})
    if not changes:
        return None
    return {"kind": "postgres_dpkg_hook", "unit": unit, "changes": changes}


def _install_dpkg_hook(host: Host, unit: str, *, reviewed: dict | None = None, require_reviewed: bool = False) -> None:
    # Preflight both paths before writing either so a foreign file never leaves a partial install.
    plan = _preflight_dpkg_hook(host, unit)
    if require_reviewed:
        approved = {}
        if reviewed is not None:
            require(reviewed.get("kind") == "postgres_dpkg_hook" and reviewed.get("unit") == unit
                    and isinstance(reviewed.get("changes"), list),
                    "plan_changed", "PostgreSQL dpkg hook migration differs from the approved upgrade plan.")
            approved = {item["path"]: item for item in reviewed["changes"] if isinstance(item, dict) and "path" in item}
        for target, _, _, state, current_sha in plan:
            if state == "identical":
                continue
            expected = {"path": target, "action": "install"} if state == "missing" else {
                "path": target, "action": "replace", "from_sha256": current_sha}
            require(approved.get(target) == expected, "plan_changed",
                    f"PostgreSQL dpkg hook state at {target} no longer matches the approved upgrade plan.")
    for target, expected_bytes, expected_mode, state, _ in plan:
        if state != "identical":
            host.owned_write(host.paths.p(target), expected_bytes, mode=expected_mode)
    for target, expected_bytes, expected_mode, _, _ in plan:
        marker_bytes = DPKG_HOOK_MARKER if target == DPKG_HOOK_PATH else DPKG_HOOK_APT_MARKER
        require(_classify_dpkg_hook_file(host, target, expected_bytes, expected_mode, marker_bytes)[0] == "identical",
                "postgres_hook_ownership", f"Failed to verify installed PostgreSQL dpkg hook at {target}.")


def install_dpkg_hook(host: Host, registry: dict | None, *, reviewed: dict | None = None,
                      require_reviewed: bool = False) -> bool:
    unit = _dpkg_hook_unit(registry)
    if not unit:
        return False
    _install_dpkg_hook(host, unit, reviewed=reviewed, require_reviewed=require_reviewed)
    return True


def _prepare_account(host, registry, journal):
    name = cluster_owner()
    account = host.run(["getent", "passwd", name], check=False)
    group = host.run(["getent", "group", name], check=False)
    require(account.returncode in (0, 2) and group.returncode in (0, 2),
            "postgres_account", "Cannot inspect the Foundry PostgreSQL account.")
    if not journal.get("account_intent"):
        require(account.returncode == group.returncode == 2
                and not host.paths.p(CLUSTER_HOME).exists(),
                "postgres_account", "An unclaimed Foundry PostgreSQL account, group or home exists.")
        journal["account_intent"] = True
        _save_cluster(host, journal)
    if group.returncode == 2:
        require(account.returncode == 2, "postgres_account", "The owned PostgreSQL group disappeared.")
        host.run(["groupadd", "--system", name])
        group = host.run(["getent", "group", name])
    fields = group.stdout.strip().split(":")
    require(len(fields) == 4 and fields[0] == name and fields[2].isdigit()
            and int(fields[2]) > 0 and not fields[3],
            "postgres_account", "The Foundry PostgreSQL group has foreign ownership or members.")
    marker = "foundry-host=" + registry["host_id"]
    if account.returncode == 2:
        require(not journal.get("start_attempted") and journal["phase"] != "ready",
                "postgres_account", "Restore the missing established PostgreSQL account.")
        host.run(["useradd", "--system", "--gid", name, "--home-dir", CLUSTER_HOME,
                  "--no-create-home", "--shell", "/usr/sbin/nologin", "--comment", marker, name])
        account = host.run(["getent", "passwd", name])
    user = account.stdout.strip().split(":")
    require(len(user) == 7 and user[0] == name and user[2].isdigit() and int(user[2]) > 0
            and user[3] == fields[2] and user[4:] == [marker, CLUSTER_HOME, "/usr/sbin/nologin"],
            "postgres_account", "The Foundry PostgreSQL account has foreign ownership.")
    _directory(host, host.paths.p(CLUSTER_HOME), 0o700, name, name)


def _discard_initialization(host, registry, journal):
    """Drop only an owned, never-started initdb tree; uncertain state is retained."""
    allocation = journal["allocation"]
    message = "Cluster initialization has data or uncertain start history; operator reconciliation is required."
    require(_initial_creation(journal), "postgres_partial_install", message)
    config = check_path(host.paths.p(allocation["config_path"]), "directory")
    data = check_path(host.paths.p(allocation["data_path"]), "directory")
    require(all(path == config for path in host.paths.p("/etc/postgresql").glob("*/foundry")),
            "postgres_partial_install", message)
    if host.paths.root == Path("/"):
        owner = pwd.getpwnam(cluster_owner()).pw_uid
        # A process that ended before it gave a new data directory to the account left it empty.
        require((not data.exists() or data.stat().st_uid == owner or data.stat().st_uid == 0 and not any(data.iterdir()))
                and (not config.exists() or config.stat().st_uid in (0, owner)),
                "postgres_partial_install", message)
    active = host.run(["systemctl", "is-active", "--quiet", allocation["unit"]], check=False)
    require(active.returncode in (3, 4) and allocation["port"] not in _listeners(host),
            "postgres_partial_install", message)
    # A killed provisioner may leave its process group running. Do not race a
    # surviving initdb or pg_createcluster, even though no server has started.
    for command in (["pgrep", "-u", cluster_owner()],
                    ["pgrep", "-f", r"(^|/| )pg_createcluster( |$)"]):
        require(host.run(command, check=False).returncode == 1, "postgres_partial_install", message)
    # initdb creates only the three built-in databases and low-OID relations.
    # postmaster.opts survives a clean shutdown; any start artifact forbids reset.
    directories = {"base", "base/1", "base/4", "base/5", "global", "pg_wal",
                   "pg_wal/archive_status", "pg_wal/summaries", "pg_xact", "pg_multixact",
                   "pg_multixact/members", "pg_multixact/offsets", "pg_commit_ts", "pg_dynshmem",
                   "pg_logical", "pg_logical/mappings", "pg_logical/snapshots", "pg_notify",
                   "pg_replslot", "pg_serial", "pg_snapshots", "pg_stat", "pg_stat_tmp",
                   "pg_subtrans", "pg_tblspc", "pg_twophase"}
    files = {"PG_VERSION", "postgresql.conf", "postgresql.auto.conf", "pg_hba.conf", "pg_ident.conf",
             "global/pg_control", "global/pg_filenode.map", "pg_logical/replorigin_checkpoint",
             "pg_wal/000000010000000000000001", "pg_xact/0000", "pg_subtrans/0000",
             "pg_multixact/members/0000", "pg_multixact/offsets/0000"}
    for path in data.rglob("*"):
        relative = path.relative_to(data).as_posix()
        info = path.lstat()
        relation = re.fullmatch(r"(?:base/(?:1|4|5)|global)/([0-9]+)(?:_(?:fsm|vm))?(?:\.[0-9]+)?", relative)
        catalog = bool(relation and 0 < int(relation[1]) < 16384)
        metadata = bool(re.fullmatch(r"base/(?:1|4|5)/(?:PG_VERSION|pg_filenode.map)", relative))
        require((stat.S_ISDIR(info.st_mode) and relative in directories)
                or (stat.S_ISREG(info.st_mode) and (relative in files or catalog or metadata)),
                "postgres_partial_install", message)
    control = data / "global/pg_control"
    if control.exists():
        result = host.run([f"/usr/lib/postgresql/{allocation['major']}/bin/pg_controldata", str(data)], check=False)
        require(result.returncode == 0 and re.search(r"(?m)^Database cluster state:\s+shut down\s*$", result.stdout),
                "postgres_partial_install", message)
    log = f"/var/log/postgresql/postgresql-{allocation['major']}-foundry.log"
    log_path = check_path(host.paths.p(log), "file")
    require(not log_path.exists() or log_path.stat().st_size == 0, "postgres_partial_install", message)
    for path in config.rglob("*"):
        relative = path.relative_to(config).as_posix()
        require((not path.is_symlink() and path.is_file() and path.parent == config and unfinished_write(path))
                or (path.is_symlink() and relative == "log" and os.readlink(path) == log)
                or (not path.is_symlink() and path.is_dir() and relative == "conf.d")
                or (not path.is_symlink() and path.is_file() and relative in {
                    "postgresql.conf", "pg_hba.conf", "pg_ident.conf", "start.conf", "pg_ctl.conf",
                    "environment", "foundry-owner.json"}), "postgres_partial_install", message)
    journal["phase"] = "recreating"
    _save_cluster(host, journal)
    # pg_dropcluster needs both directories even when initdb died before publishing
    # them, or an earlier drop died between them. Pin its deletion target instead of
    # trusting a partial config's paths.
    _directory(host, config, owner=cluster_owner(), group=cluster_owner())
    _directory(host, data, owner=cluster_owner(), group=cluster_owner())
    # It removes only the files of PostgreSQL's own tools, and then the directory only if that is empty.
    for path in [_owner_path(host, allocation), *filter(unfinished_write, config.iterdir())]:
        path.unlink(missing_ok=True)
    host.owned_write(config / "postgresql.conf", "data_directory = " + _sql(allocation["data_path"])
                     + "\nport = " + str(allocation["port"]) + "\n", owner=cluster_owner(), group=cluster_owner())
    host.run(["pg_dropcluster", str(allocation["major"]), "foundry"], timeout=180)
    require(not config.exists() and not data.exists(), "postgres_partial_install", message)


def _configure_cluster(host, registry, allocation, tls):
    config = host.paths.p(allocation["config_path"])
    data = host.paths.p(allocation["data_path"])
    _directory(host, config, 0o750, cluster_owner(), cluster_owner())
    _directory(host, data, 0o700, cluster_owner(), cluster_owner())
    _directory(host, config / "conf.d", 0o755, cluster_owner(), cluster_owner())
    host.owned_write(config / "foundry.crt", tls["cert"].read_bytes(), owner=cluster_owner(), group=cluster_owner())
    host.owned_write(config / "foundry.key", tls["key"].read_bytes(), mode=0o600, owner=cluster_owner(), group=cluster_owner())
    host.owned_write(config / "conf.d/foundry.conf", _configuration(allocation),
                     owner=cluster_owner(), group=cluster_owner())
    _publish_hba(host, registry, running=False)
    host.owned_write(host.paths.p("/etc/systemd/system/" + allocation["unit"]), _unit(allocation))
    _install_dpkg_hook(host, allocation["unit"])


def archive_reload_required(cluster, command):
    return command != cluster.get("archive_command", "") or "archive_timeout" not in cluster


def prepare(host: Host, registry: dict, *, shared_service_plan: dict | None = None) -> None:
    observed = inspect(host, registry)
    if observed["state"] == "ready":
        if shared_service_plan is None:
            prepare_tls(host, registry)
        pending = _cluster_journal(host, registry).get("archive_transition", {})
        if pending.get("phase") == "publishing":
            require(shared_service_plan is None or shared_service_plan.get("archive_command") == pending["new"],
                    "postgres_shared_plan", "Finish the pending archive publication before planning another change.")
            shared_service_plan = dict(observed, archive_command=pending["new"])
        if shared_service_plan is not None:
            cluster = registry["shared"]["postgresql"]
            command = _archive_plan(cluster, shared_service_plan)
            if archive_reload_required(cluster, command):
                journal = _cluster_journal(host, registry)
                journal["archive_transition"] = {"old": cluster.get("archive_command", ""), "new": command, "phase": "publishing"}
                _save_cluster(host, journal)
                changed = dict(cluster, archive_command=command, archive_timeout=ARCHIVE_TIMEOUT)
                host.owned_write(host.paths.p(cluster["config_path"]) / "conf.d/foundry.conf", _configuration(changed),
                                 owner=cluster_owner(), group=cluster_owner())
                host.run(["pg_ctlcluster", str(cluster["major"]), "foundry", "reload"])
                result = _psql(host, registry, "SHOW archive_command;")
                require(_text(result) == command, "postgres_archive_pending", "Archive command publication awaits reconciliation.")
                cluster.update(archive_command=command, archive_timeout=ARCHIVE_TIMEOUT)
                journal["allocation"].update(archive_command=command, archive_timeout=ARCHIVE_TIMEOUT)
                host.journal(registry)
                journal["archive_transition"]["phase"] = "complete"
                _save_cluster(host, journal)
            elif pending.get("phase") == "publishing":
                journal = _cluster_journal(host, registry)
                journal["allocation"].update(archive_command=command, archive_timeout=ARCHIVE_TIMEOUT)
                journal["archive_transition"]["phase"] = "complete"
                _save_cluster(host, journal)
        _publish_hba(host, registry, running=True)
        _install_dpkg_hook(host, observed["unit"])
        return
    major = observed["major"]
    journal = _cluster_journal(host, registry)
    if journal is None:
        sized = capacity.postgres(capacity.allocation_memory(host, "postgres_capacity"))
        allocation = _allocation(major, observed["port"], secrets.token_hex(32), sized)
        allocation["state"] = "preparing"
        if shared_service_plan is not None:
            allocation["archive_command"] = _archive_plan(allocation, shared_service_plan)
        journal = {"host_id": registry["host_id"], "allocation": allocation, "phase": "reserved"}
        _save_cluster(host, journal)
    allocation = journal["allocation"]
    registry.setdefault("shared", {})["postgresql"] = dict(allocation)
    host.journal(registry)
    required = {f"postgresql-{major}": f"/usr/lib/postgresql/{major}/bin/postgres",
                f"postgresql-client-{major}": f"/usr/lib/postgresql/{major}/bin/psql",
                "postgresql-common": "/usr/bin/pg_createcluster", "openssl": "/usr/bin/openssl",
                "ca-certificates": "/usr/sbin/update-ca-certificates"}
    missing = [name for name, binary in required.items() if not host.paths.p(binary).is_file()]
    packages.install_missing(host, missing)
    _prepare_account(host, registry, journal)
    tls = prepare_tls(host, registry)
    config, data = host.paths.p(allocation["config_path"]), host.paths.p(allocation["data_path"])
    if journal["phase"] == "reserved":
        require(not config.exists() and not data.exists(), "postgres_ownership", "A cluster appeared after the Foundry reservation.")
        journal.update(phase="creating", creation_intent=True, start_attempted=False, start_succeeded=False)
        _save_cluster(host, journal)
    if journal["phase"] in {"creating", "recreating"}:
        if config.exists() or data.exists():
            _discard_initialization(host, registry, journal)
        _directory(host, host.paths.p(SOCKET), 0o755, cluster_owner(), cluster_owner())
        # initdb runs as the cluster account; newer postgresql-common creates this
        # version directory through the caller's umask, which may make it root-only.
        _directory(host, data.parent, 0o755, cluster_owner(), cluster_owner())
        journal["phase"] = "creating"
        _save_cluster(host, journal)
        host.run(["pg_createcluster", str(major), "foundry", "--user", cluster_owner(),
                  "--group", cluster_owner(), "--datadir", allocation["data_path"],
                  "--port", str(allocation["port"]), "--socketdir", SOCKET, "--start-conf=manual",
                  "--", "--data-checksums", "--encoding=UTF8",
                  "--auth-local=peer", "--auth-host=scram-sha-256"], timeout=180)
        require(config.is_dir() and (data / "PG_VERSION").is_file()
                and (data / "PG_VERSION").read_text().strip() == str(major)
                and (config / "postgresql.conf").is_file(), "postgres_partial_install",
                "The claimed cluster creation is incomplete; retry the same allocation.")
        host.owned_write(_owner_path(host, allocation), json.dumps({"host_id": registry["host_id"], "ownership_token": allocation["ownership_token"]}) + "\n")
        journal["phase"] = "configuring"
        _save_cluster(host, journal)
    if journal["phase"] == "configuring":
        _configure_cluster(host, registry, allocation, tls)
        host.run(["systemctl", "daemon-reload"])
        journal = _cluster_journal(host, registry)
        journal["phase"] = "starting"
        _save_cluster(host, journal)
    cluster = registry["shared"]["postgresql"]
    active = _probe(host, ["systemctl", "is-active", "--quiet", allocation["unit"]])
    if not _ok(active):
        require(allocation["port"] not in _listeners(host), "postgres_port_conflict", "The reserved Foundry PostgreSQL port is occupied.")
        host.run(["systemctl", "enable", allocation["unit"]])
        journal["start_attempted"] = True
        _save_cluster(host, journal)
        host.run(["systemctl", "start", allocation["unit"]], timeout=120)
    journal["start_succeeded"] = True
    _save_cluster(host, journal)
    cluster["state"] = "ready"
    _verify_settings(host, registry)
    _publish_hba(host, registry, running=True)
    _install_dpkg_hook(host, allocation["unit"])
    # HBA does not allow a shared TCP admin role. The first instance's actual
    # verify-full login records PostgreSQL trust separately in provision().
    journal = _cluster_journal(host, registry)
    journal["phase"] = "ready"
    journal["allocation"]["state"] = "ready"
    _save_cluster(host, journal)
    host.journal(registry)


def provision(host: Host, registry: dict, entry: dict, credentials: dict) -> None:
    """Converge this UUID-owned database and role using supplied private credentials.

    Read names from entry['allocations']; verify ownership before reuse, preserve
    existing data/passwords, and journal completed_steps after verified creation.
    Credentials and their derived hashes never enter the public registry.
    """
    observed = inspect(host, registry)
    owned = _cluster(registry)
    require(observed.get("state") == "ready" and observed.get("owner") == "foundry"
            and observed.get("cluster") == "foundry" and observed.get("port") == owned["port"]
            and observed.get("ownership_token") == owned["ownership_token"],
            "postgres_ownership", "Foundry cluster ownership must be verified before provisioning.")
    _publish_hba(host, registry, running=True)
    _provision_database(host, registry, entry, credentials)


def _cluster(registry: dict) -> dict:
    """Require an explicit dedicated-cluster allocation before any connection."""
    cluster = registry.get("shared", {}).get("postgresql", {})
    require(_allocation_valid(cluster) and cluster.get("state") == "ready",
            "postgres_ownership", "Only the verified dedicated Foundry cluster may be used.")
    return cluster


def _psql(host: Host, registry: dict, sql: str, database: str = "postgres", transaction: bool = False):
    cluster = _cluster(registry)
    command = ["runuser", "-u", cluster_owner(), "--", f"/usr/lib/postgresql/{cluster['major']}/bin/psql",
               "-X", "-qAt", "--no-password", "-h", cluster["socket_directory"],
               "-p", str(cluster["port"]), "-d", database, "-v", "ON_ERROR_STOP=1", "-f", "-"]
    if transaction:
        command.append("--single-transaction")
    return host.run(command, input=sql, timeout=30)


def _sql(value: str) -> str:
    return "'" + value.replace("'", "''") + "'"


def _probe(host: Host, args: list[str], **kwargs):
    try:
        return host.run(args, check=False, **kwargs)
    except (OSError, DeployError):
        return None


def _ok(result) -> bool:
    return result is not None and result.returncode == 0


def _text(result) -> str:
    if not _ok(result):
        return ""
    output = result.stdout or ""
    return (output.decode() if isinstance(output, bytes) else output).strip()


def _pending_path(host: Host, entry: dict) -> Path:
    directory = host.paths.p(instance_paths(entry["name"])["private"])
    host.check_control_directory(directory)
    return check_path(directory / "postgres.json", "file")


def _creation_pending(host: Host, entry: dict) -> bool:
    path = _pending_path(host, entry)
    if not path.exists():
        return False
    info = path.stat()
    require(not info.st_mode & 0o077 and (info.st_uid == 0 or host.paths.root != Path("/")),
            "postgres_ownership", "PostgreSQL journal must be root-owned and private.")
    value = read_json(path)
    require(isinstance(value, dict) and value.get("instance_id") == entry["profile"]["instance_id"]
            and type(value.get("database_create_pending")) is bool,
            "postgres_ownership", "PostgreSQL pending journal identity mismatch.")
    return value["database_create_pending"]


def _record_creation(host: Host, entry: dict, pending: bool) -> None:
    path = _pending_path(host, entry)
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    require(not path.parent.stat().st_mode & 0o077, "postgres_ownership", "PostgreSQL journal directory must be private.")
    host.owned_write(path, json.dumps({"instance_id": entry["profile"]["instance_id"],
                                      "database_create_pending": pending}) + "\n", mode=0o600)


def _step(host: Host, registry: dict, entry: dict) -> None:
    if "database" not in entry["provisioning"]["completed_steps"]:
        entry["provisioning"]["completed_steps"].append("database")
        host.journal(registry, entry)


def _pg_resources(host: Host, registry: dict, entry: dict) -> dict:
    name = _sql(entry["allocations"]["database"])
    sql = f"""SELECT json_build_object(
'role', (SELECT json_build_object('marker', shobj_description(oid,'pg_authid'),
 'superuser', rolsuper, 'createdb', rolcreatedb, 'createrole', rolcreaterole,
 'replication', rolreplication, 'bypassrls', rolbypassrls, 'login', rolcanlogin,
 'memberships', (SELECT count(*) FROM pg_auth_members WHERE member=pg_roles.oid),
 'members', (SELECT count(*) FROM pg_auth_members WHERE roleid=pg_roles.oid))
 FROM pg_roles WHERE rolname={name}),
'database', (SELECT json_build_object('owner',pg_get_userbyid(datdba),
 'marker',shobj_description(oid,'pg_database'), 'public_access',
 EXISTS(SELECT 1 FROM aclexplode(COALESCE(datacl,acldefault('d',datdba))) a WHERE a.grantee=0 AND a.privilege_type IN ('CONNECT','TEMPORARY')),
 'foreign_access', EXISTS(SELECT 1 FROM aclexplode(COALESCE(datacl,acldefault('d',datdba))) a WHERE a.grantee NOT IN (0,datdba) AND a.privilege_type IN ('CONNECT','TEMPORARY','CREATE'))) FROM pg_database WHERE datname={name}));
"""
    return json.loads(_psql(host, registry, sql).stdout)


def _database_policy_ok(host: Host, registry: dict, entry: dict, database: dict) -> bool:
    if not database or database.get("public_access") is not False:
        return False
    sql = ("SELECT count(*) FROM pg_namespace n, LATERAL "
           "aclexplode(COALESCE(n.nspacl,acldefault('n',n.nspowner))) a "
           "WHERE n.nspname='public' AND a.grantee=0 AND a.privilege_type='CREATE';")
    return _text(_psql(host, registry, sql, database=entry["allocations"]["database"])) == "0"


def _validate_pg_resources(entry: dict, value: dict, *, database_create_pending: bool = False) -> None:
    role, database = value["role"], value["database"]
    if role:
        if (role.get("marker") != marker(entry) or role.get("login") is not True or role.get("memberships") != 0 or role.get("members") != 0
                or any(role.get(key) for key in ("superuser", "createdb", "createrole", "replication", "bypassrls"))):
            raise DeployError("provision_conflict", "PostgreSQL role ownership or privilege mismatch")
    if database:
        # CREATE DATABASE cannot join a transaction. The durable pending claim
        # precedes CREATE; only its uniquely marked owner can complete the comment.
        pending = database_create_pending
        if (database.get("owner") != entry["allocations"]["database"] or database.get("foreign_access") is not False or not role or
                (database.get("marker") != marker(entry) and not (pending and database.get("marker") is None))):
            raise DeployError("provision_conflict", "PostgreSQL database ownership mismatch")


def _verify_pg_password(host: Host, registry: dict, entry: dict, credentials: dict, database: str | None = None) -> None:
    cluster = _cluster(registry)
    target = database or entry["allocations"]["database"]
    environment = {"PGPASSWORD": credentials["database_password"], "PGSSLMODE": "verify-full", "PGSSLROOTCERT": ROOTS,
                   "PGCONNECT_TIMEOUT": "5", "PGOPTIONS": "-c statement_timeout=5000"}

    def login(address, destination=target, **changes):
        return _probe(host, [f"/usr/lib/postgresql/{cluster['major']}/bin/psql", "-X", "-qAt", "--no-password",
                            "-h", address, "-p", str(cluster["port"]), "-U", entry["allocations"]["database"],
                            "-d", destination, "-c", "SELECT 1"], env=dict(environment, **changes), timeout=10)

    def positive(address):
        answered = _text(login(address)) == "1"
        # PostgreSQL starts without an address whose port is taken. That is no wrong credential.
        missing = [] if answered else [item for item in ("127.0.0.1", "::1") if cluster["port"] not in _listeners(host, item)]
        require(not missing, "postgres_port_unavailable",
                f"PostgreSQL does not listen on port {cluster['port']} of {' and '.join(missing)}. Another program or connection "
                f"can have held the port when it started. When the port is free, run systemctl restart {cluster['unit']} and try again.")
        require(answered, "provision_conflict",
                "Stored PostgreSQL credential failed verified TLS; restore credentials, never rotate automatically.")

    def denial(result, messages, code):
        error = (result.stderr or "").lower() if result is not None else ""
        require(result is not None and result.returncode != 0 and any(message in error for message in messages),
                code, "PostgreSQL denial did not prove the required authentication policy.")

    forbidden = {"postgres"}
    forbidden.update(item["allocations"]["database"] for item in registry.get("instances", {}).values()
                     if item["allocations"]["database"] != target and "database" in item["provisioning"]["completed_steps"])
    for address in ("localhost", "127.0.0.1", "::1"):
        positive(address)
        denial(login(address, PGPASSWORD="invalid-" + secrets.token_hex(32)),
               ("password authentication failed",), "postgres_password_bypass")
        denial(login(address, PGSSLMODE="disable"), ("pg_hba.conf rejects connection", "no pg_hba.conf entry"), "postgres_plaintext")
        for other_database in sorted(forbidden):
            denial(login(address, other_database), ("pg_hba.conf rejects connection", "no pg_hba.conf entry", "permission denied for database"),
                   "postgres_cross_database")
        positive(address)
    record_trust_probe(host, registry, "postgresql")


def _provision_database(host: Host, registry: dict, entry: dict, credentials: dict) -> None:
    """Converge only this marked role/database after dedicated-cluster discovery."""
    value = _pg_resources(host, registry, entry)
    _validate_pg_resources(entry, value, database_create_pending=_creation_pending(host, entry))
    name, ownership = _sql(entry["allocations"]["database"]), _sql(marker(entry))
    if not value["role"]:
        # CREATE and its ownership comment commit together. Password SQL goes
        # through stdin only; psql -q prevents successful SQL echoing.
        password = _sql(credentials["database_password"])
        sql = f"""SET LOCAL log_statement = 'none';
SET LOCAL log_min_error_statement = 'panic';
SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD %L', {name}, {password}) \\gexec
SELECT format('COMMENT ON ROLE %I IS %L', {name}, {ownership}) \\gexec
"""
        _psql(host, registry, sql, transaction=True)
    if not value["database"]:
        _record_creation(host, entry, True)
        _psql(host, registry, f"SELECT format('CREATE DATABASE %I OWNER %I', {name}, {name}) \\gexec\n")
    if value["database"] and value["database"].get("marker") == marker(entry) and _database_policy_ok(host, registry, entry, value["database"]):
        _verify_pg_password(host, registry, entry, credentials)
        if _creation_pending(host, entry):
            _record_creation(host, entry, False)
        _step(host, registry, entry)
        return
    _psql(host, registry, f"SELECT format('COMMENT ON DATABASE %I IS %L', {name}, {ownership}) \\gexec\n"
               f"SELECT format('REVOKE CONNECT, TEMPORARY ON DATABASE %I FROM PUBLIC', {name}) \\gexec\n", transaction=True)
    # PostgreSQL 15+ defaults public-schema ownership to pg_database_owner;
    # explicitly remove PUBLIC CREATE for installations whose templates differ.
    _psql(host, registry, "REVOKE CREATE ON SCHEMA public FROM PUBLIC;\n", database=entry["allocations"]["database"], transaction=True)
    _verify_pg_password(host, registry, entry, credentials)
    _record_creation(host, entry, False)
    _step(host, registry, entry)



def recovery_limit(name, value):
    """Replay cannot run below the primary's limits. Capacity can raise max_connections
    after the base backup, and a standby may be set higher than its primary."""
    return max(value, capacity.MAX_CONNECTIONS) if name == "max_connections" else value


def _restored_limits(host, major, data):
    output = host.run([f"/usr/lib/postgresql/{major}/bin/pg_controldata", str(data)]).stdout
    fields = dict(line.split(":", 1) for line in output.splitlines() if ":" in line)
    names = {"max_connections": "max_connections", "max_worker_processes": "max_worker_processes",
             "max_wal_senders": "max_wal_senders", "max_prepared_transactions": "max_prepared_xacts",
             "max_locks_per_transaction": "max_locks_per_xact"}
    limits = {}
    for name, control in names.items():
        value = fields.get(control + " setting", "").strip()
        require(value.isdigit() and int(value) <= 100000, "recovery_limits", "Restored pg_control has invalid recovery limits.")
        limits[name] = recovery_limit(name, int(value))
    return "".join(f"{name} = {value}\n" for name, value in limits.items()), fields.get("Database system identifier", "").strip()


def _rebind_recovered_database(host, registry, entry, credentials):
    """Verify old ownership before changing only host identity comments; never passwords."""
    import copy
    previous = copy.deepcopy(entry)
    previous["host_id"] = entry["recovered_from"]["host_id"]
    resources = _pg_resources(host, registry, entry)
    require(resources.get("role") and resources.get("database"), "recovery_database_missing", "The recovered instance database and role must already exist.")
    for resource in resources.values():
        if resource and resource.get("marker") == marker(entry):
            resource["marker"] = marker(previous)
    _validate_pg_resources(previous, resources)
    require(_database_policy_ok(host, registry, entry, resources["database"]),
            "recovery_database_policy", "Recovered database policy differs from the Foundry contract.")
    name, ownership = _sql(entry["allocations"]["database"]), _sql(marker(entry))
    _psql(host, registry, f"SELECT format('COMMENT ON ROLE %I IS %L', {name}, {ownership}) \\gexec\n"
          f"SELECT format('COMMENT ON DATABASE %I IS %L', {name}, {ownership}) \\gexec\n", transaction=True)
    _verify_pg_password(host, registry, entry, credentials)
    _step(host, registry, entry)


def recover_cluster(host, registry, entry, operation, repository, port):
    """Restore into a reserved allocation and publish the normal managed owner records.

    The restore oneshot keeps its successful result until the phase is durable.
    Once replay begins, no path here deletes or restores the data again.
    """
    import backup
    import time
    from runtime_config import read_credentials

    intent, source = operation["intent"], operation["source"]
    journal = _cluster_journal(host, registry)
    if journal is None:
        allocation = _allocation(intent["major"], port, operation["cluster_token"],
                                 capacity.postgres(capacity.allocation_memory(host, "postgres_capacity")))
        allocation.update(state="preparing", archive_mode="off" if intent["mode"] == "rehearsal" else "on",
                          archive_command="" if intent["mode"] == "rehearsal" else backup._archive_command())
        journal = {"host_id": registry["host_id"], "allocation": allocation, "phase": "reserved",
                   "recovery": {"operation_id": intent["operation_id"], "source": source, "phase": "reserve"}}
        _save_cluster(host, journal)
    recovery = journal.get("recovery", {})
    require(recovery.get("operation_id") == intent["operation_id"] and recovery.get("source") == source,
            "recovery_conflict", "PostgreSQL allocation belongs to another recovery.")
    allocation = journal["allocation"]
    registry["shared"]["postgresql"] = dict(allocation)
    host.journal(registry)
    def phase(value):
        recovery["phase"] = value
        journal["recovery"] = recovery
        _save_cluster(host, journal)
    data = host.paths.p(allocation["data_path"])
    configuration = host.paths.p(allocation["config_path"])
    isolated = host.paths.p(CLUSTER_HOME) / ("recovery-" + intent["operation_id"])
    socket = isolated / "socket"
    restore_unit = "foundry-recover-" + intent["operation_id"] + "-restore.service"
    replay_unit = "foundry-recover-" + intent["operation_id"] + "-replay.service"
    restore_path = host.paths.p("/etc/systemd/system/" + restore_unit)
    replay_path = host.paths.p("/etc/systemd/system/" + replay_unit)
    if recovery["phase"] == "reserve":
        _prepare_account(host, registry, journal)
        for directory in (data.parent, isolated, socket):
            _directory(host, directory, 0o700, cluster_owner(), cluster_owner())
        require(not data.exists(), "recovery_conflict", "Reserved recovery data path is not empty.")
        backup._write_private(host, host.paths.p(backup.REPOSITORY),
                              {**repository, "host_id": registry["host_id"], "cluster_token": allocation["ownership_token"]})
        for directory in (backup.CONFIG_DIR, backup.WORK):
            backup._cluster_owned_directory(host, directory)
        backup._install_configuration(host, allocation)
        phase("restore")
    if recovery["phase"] == "restore":
        size = source.get("size")
        import shutil
        require(type(size) is int and size > 0 and shutil.disk_usage(data.parent).free >= 2 * size + 256 * 1024 * 1024,
                "recovery_space", "Insufficient space for restore and WAL replay.")
        options = ["--pg1-path=" + str(data), "--set=" + source["label"], "--archive-mode=off",
                   "--tablespace-map-all=" + str(isolated / "tablespaces")]
        if intent["target_time"]:
            options += ["--type=time", "--target=" + intent["target_time"], "--target-action=promote"]
        backup._restore_database(host, restore_unit, restore_path, options, retain=True)
        phase("restored")
    if recovery["phase"] == "restored":
        backup._stop_drill(host, restore_unit)
        limits, system_id = _restored_limits(host, allocation["major"], data)
        require(system_id == source["system_id"] and (data / "PG_VERSION").read_text().strip() == str(allocation["major"]),
                "recovery_identity", "Restored data does not match the selected repository cluster.")
        backup._restore_configuration(host, isolated, data, socket, limits)
        # The same isolation settings as a drill, with target promotion selected by
        # the restore command. No TCP, old HBA/includes or archiving during replay.
        content = ("# Foundry owned recovery replay\n[Unit]\nDescription=Foundry recovery replay\n"
                   f"[Service]\nType=simple\nUser={cluster_owner()}\nGroup={cluster_owner()}\nUMask=0077\n"
                   f"ExecStart=/usr/lib/postgresql/{allocation['major']}/bin/postgres -D {data} "
                   f"-c config_file={isolated}/postgresql.conf -c hba_file={isolated}/pg_hba.conf\n"
                   "KillSignal=SIGINT\nKillMode=mixed\nTimeoutStopSec=120\nRestart=no\n")
        backup._owned_public(host, replay_path, content, "# Foundry owned recovery replay")
        phase("replay")
    if recovery["phase"] == "replay":
        host.run(["systemctl", "daemon-reload"])
        # Starting an already active replay service reattaches to that process.
        require(host.run(["systemctl", "is-failed", "--quiet", replay_unit], check=False).returncode != 0,
                "recovery_replay_failed", "Recovery replay failed; inspect its journal before resuming.")
        host.run(["systemctl", "start", replay_unit])
        deadline = time.monotonic() + backup.DRILL_REPLAY_SECONDS
        while True:
            try:
                result = backup._admin(host, allocation, "SELECT NOT pg_is_in_recovery();\n", socket=str(socket), port=55433)
                if result.stdout.strip() == "t":
                    break
            except DeployError:
                pass
            require(host.run(["systemctl", "is-failed", "--quiet", replay_unit], check=False).returncode != 0,
                    "recovery_replay_failed", "Recovery replay failed; inspect its service journal.")
            require(time.monotonic() < deadline, "recovery_target_unreached", "Recovery has not promoted at its target; resume this operation after inspection.")
            time.sleep(.5)
        phase("promoted")
    if recovery["phase"] == "promoted":
        backup._stop_drill(host, replay_unit)
        tls = prepare_tls(host, registry)
        _directory(host, configuration, 0o750, cluster_owner(), cluster_owner())
        _directory(host, host.paths.p(SOCKET), 0o755, cluster_owner(), cluster_owner())
        host.owned_write(configuration / "postgresql.conf",
                         "# Foundry recovered cluster\n" +
                         f"data_directory = {_sql(allocation['data_path'])}\n"
                         f"hba_file = {_sql(allocation['config_path'] + '/pg_hba.conf')}\n"
                         "include_dir = 'conf.d'\n", owner=cluster_owner(), group=cluster_owner())
        host.owned_write(configuration / "start.conf", "manual\n")
        host.owned_write(configuration / "pg_ctl.conf", "pg_ctl_options = ''\n")
        host.owned_write(_owner_path(host, allocation), json.dumps({"host_id": registry["host_id"], "ownership_token": allocation["ownership_token"]}) + "\n")
        journal["phase"] = "configuring"
        _save_cluster(host, journal)
        _configure_cluster(host, registry, allocation, tls)
        journal = _cluster_journal(host, registry)
        recovery = journal["recovery"]
        phase("managed")
    if recovery["phase"] == "managed":
        log = check_path(host.paths.p(f"/var/log/postgresql/postgresql-{allocation['major']}-foundry.log"), "file")
        if not log.exists():
            host.owned_write(log, "", mode=0o640, owner=cluster_owner(), group=cluster_owner())
        if host.paths.root == Path("/"):
            require(log.stat().st_uid == pwd.getpwnam(cluster_owner()).pw_uid,
                    "postgres_ownership", "Recovered PostgreSQL log has an unexpected owner.")
        host.run(["systemctl", "daemon-reload"])
        journal.update(phase="starting", start_attempted=True)
        _save_cluster(host, journal)
        host.run(["systemctl", "enable", "--now", allocation["unit"]], timeout=120)
        registry["shared"]["postgresql"]["state"] = "ready"
        _verify_settings(host, registry)
        _publish_hba(host, registry, running=True)
        _install_dpkg_hook(host, allocation["unit"])
        journal = _cluster_journal(host, registry)
        recovery = journal["recovery"]
        journal.update(phase="ready", start_succeeded=True)
        journal["allocation"]["state"] = "ready"
        _save_cluster(host, journal)
        host.journal(registry)
        _rebind_recovered_database(host, registry, entry, read_credentials(host, entry))
        phase("complete")
    # Completed recovery is checked through the normal owner, including restored
    # passwords, TLS, resource policy and exact settings, before backup can start.
    inspect(host, registry)
    if intent["mode"] == "takeover":
        registry["shared"]["backup"] = {"owner": "foundry", "stanza": backup.STANZA,
                                          "pgbackrest_config": backup.CONFIG,
                                          "retention_full_type": "time", "retention_full_days": backup.BACKUP_POLICY["full_retention_days"]}
        entry["backup"].update(destination_ref=backup.CONFIG, policy=dict(backup.BACKUP_POLICY))
    host.journal(registry, entry)
