"""Bootstrap orchestration across the shared service and lifecycle owners.

No default PostgreSQL/Redis service is adopted or restarted. Shared services,
certificates and backups keep their own validated ownership boundaries.
"""
from __future__ import annotations

import copy
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import uuid

from contracts import (DeployError, HOST_ROOTS, PREFIX, REDIS_UNIT, REGISTRY_SCHEMA, LAYOUT_VERSION, PORT_FIRST, PORT_LAST,
    atomic_json, check_path, dump_env, identity, instance_paths, is_feature, marker, now, read_json, require,
    validate_profile, validate_project, reserve_runtime_storage, select_runtime_storage)
from topology import selected_units, instance_units, validate_topology
from runtime_config import (CREDENTIAL_KEYS, read_credentials as _credentials, runtime_environment,
    validate_runtime_environment, initialize_bootstrap_secrets, _instance_group, _read_value_file)
from edge import edge_findings, edge_template, nginx_variable
import firewall
import external_listeners
import uploads
import capacity
import packages
import postgres
import redis_acl
import reserved_ports
import certificates
import backup
import upgrades

_marker = marker

# Bootstrap intake remains correctable only until its consuming step succeeds.
BOOTSTRAP_SECRET_STEPS = {
    "app_storage": ("configuration", "ACTION=config"),
    "configuration": ("configuration", "ACTION=config"),
    "backup_s3": ("backup", "ACTION=backup-keys-rotate"),
    "age_recipients": ("backup", "ACTION=backup-recipients-rotate"),
    "cloudflare_dns_token": ("certificate", "ACTION=dns-token-rotate"),
    "encryption": (None, 'ACTION="keys rotate"'),
}


def _journal(host, registry, entry=None):
    host.journal(registry, entry)


def _mkdir(host, path, mode=0o755, owner="root", group="root"):
    check_path(path, "directory")
    path.mkdir(parents=True, exist_ok=True)
    host.run(["chmod", f"{mode:05o}", str(path)])
    host.run(["chown", owner + ":" + group, str(path)])


def _ensure_roots(host):
    # Establish traversal roots before any child, independent of the umask that
    # implicit parent creation would otherwise inherit.
    for path, mode in HOST_ROOTS:
        target = host.paths.p(path)
        check_path(target, "directory")
        target.mkdir(parents=True, exist_ok=True)
        check_path(target, "directory")
        info = target.stat()
        if host.paths.root == Path("/"):
            require(info.st_uid == 0, "unsafe_path", "A Foundry root directory is not root-owned.")
            if info.st_gid != 0:
                os.chown(target, 0, 0)
        if info.st_mode & 0o7777 != mode:
            os.chmod(target, mode)


def _owned_write(host, path, content, mode=0o644, owner="root", group="root"):
    return host.owned_write(path, content, mode, owner, group)


def _step(host, registry, entry, name):
    if name not in entry["provisioning"]["completed_steps"]:
        entry["provisioning"]["completed_steps"].append(name)
        _journal(host, registry, entry)


def _probe(host, args, **kwargs):
    try:
        return host.run(args, check=False, **kwargs)
    except (OSError, DeployError):
        return None


def _ok(result):
    return result is not None and result.returncode == 0


def _text(result):
    if not _ok(result):
        return ""
    out = result.stdout or ""
    return (out.decode() if isinstance(out, bytes) else out).strip()


def _read(path):
    check_path(path)
    return path.read_text(encoding="utf-8")


def _read_system_file(host, path, roots=("/etc", "/usr/lib")):
    # Distro identity files are not deployment control paths: Ubuntu ships
    # /etc/os-release as a symlink into /usr/lib. Follow it only to a bounded
    # regular file under a system root; control paths keep check_path's rule.
    resolved = Path(os.path.realpath(host.paths.p(path)))
    allowed = [Path(os.path.realpath(host.paths.p(root))) for root in roots]
    if not any(resolved == root or root in resolved.parents for root in allowed) or not resolved.is_file():
        raise DeployError("unsafe_path", "A system identity file resolves outside the system roots.")
    if resolved.stat().st_size > 65536:
        raise DeployError("unsafe_path", "A system identity file is unexpectedly large.")
    return resolved.read_text(encoding="utf-8")


def _installed(host, package):
    return _text(_probe(host, ["dpkg-query", "-W", "-f=${Status}", package])) == "install ok installed"


def _listeners(host):
    result = _probe(host, ["ss", "-Hltn"])
    if not _ok(result):
        raise DeployError("provision_conflict", "listener inspection failed; refusing allocations")
    ports = set()
    for line in _text(result).splitlines():
        columns = line.split()
        if len(columns) < 4:
            raise DeployError("provision_conflict", "unrecognized listener output")
        match = re.search(r":([0-9]+)$", columns[3])
        if not match:
            raise DeployError("provision_conflict", "unrecognized listener address")
        ports.add(int(match.group(1)))
    return ports


def _account(host, entry):
    result = _probe(host, ["getent", "passwd", entry["name"]])
    if result is None or result.returncode not in (0, 2):
        raise DeployError("provision_conflict", "account inspection failed")
    fields = _text(result).split(":") if result.returncode == 0 else None
    if fields and (len(fields) != 7 or fields[0] != entry["name"]
                   or not all(value.isdigit() and int(value) > 0 for value in fields[2:4]) or fields[4] != _marker(entry).replace(":", "=") or fields[5] != instance_paths(entry["name"])["data"] or fields[6] != "/usr/sbin/nologin"):
        raise DeployError("provision_conflict", "system account ownership mismatch")
    if fields:
        _instance_group(host, entry, fields)
    return fields


def _site_checks(host, entry):
    name, domain = entry["name"], entry["profile"]["domain"].lower()
    site = host.paths.p(f"/etc/nginx/sites-available/{PREFIX}-{name}.conf")
    enabled = host.paths.p(f"/etc/nginx/sites-enabled/{PREFIX}-{name}.conf")
    check_path(site)
    content = _read(site) if site.exists() else ""
    if site.exists() and not (content.startswith("# " + _marker(entry) + "\n") or
            entry["topology"]["schema"] == 2 and content.startswith("# Foundry runtime admission " + entry["profile"]["instance_id"] + "\n")
            and "\n# " + _marker(entry) + "\n" in content):
        raise DeployError("provision_conflict", "nginx site has foreign ownership")
    if enabled.is_symlink():
        expected = f"../sites-available/{PREFIX}-{name}.conf"
        if os.readlink(enabled) != expected:
            raise DeployError("provision_conflict", "nginx enabled-site link has foreign ownership")
    elif enabled.exists():
        raise DeployError("provision_conflict", "nginx enabled-site path is not the owned link")
    # nginx -T expands includes, so custom conf.d paths and wildcard server
    # names are examined as well as the distribution sites directories.
    if packages.binary_available(host, "nginx") or _installed(host, "nginx") or _installed(host, "nginx-core"):
        result = _probe(host, ["nginx", "-T"])
        if not _ok(result):
            raise DeployError("provision_conflict", "nginx configuration inspection failed")
        files = re.split(r"(?m)^# configuration file (.+):$", result.stdout or "")
        require(len(files) > 1 and any(content.strip() for content in files[2::2]),
                "provision_conflict", "nginx effective configuration is uninspectable")
        for index in range(1, len(files), 2):
            current, content = files[index], files[index + 1]
            if current in {str(site), str(enabled)}:
                continue
            content = re.sub(r"(?m)#.*$", "", content)
            for declaration in re.finditer(r"\bserver_name\s+([^;]+);", content, re.S):
                for raw in declaration.group(1).split():
                    item = raw.strip("\"'").lower()
                    conflict = (item == domain or item.startswith("~") or "$" in item
                                or item.startswith("*.") and domain.endswith(item[1:])
                                or item.endswith(".*") and domain.startswith(item[:-1])
                                or item.startswith(".") and (domain == item[1:] or domain.endswith(item)))
                    if conflict:
                        raise DeployError("provision_conflict", "domain conflicts with an existing or uninspectable nginx server_name")
    _unit_checks(host, entry)


def _unit_checks(host, entry, units=None):
    for name in (instance_units(entry) if units is None else units).values():
        unit = host.paths.p(f"/etc/systemd/system/{name}")
        check_path(unit)
        if unit.exists() and not _read(unit).startswith("# " + _marker(entry) + "\n"):
            raise DeployError("provision_conflict", "service unit has foreign ownership")
        if unit.exists():
            info = unit.stat()
            require(not info.st_mode & 0o022 and (info.st_uid == 0 or host.paths.root != Path("/")),
                    "provision_conflict", "service unit ownership or permissions are unsafe")
        template = name.split("@", 1)[0] + "@.service"
        for directory in ("/etc/systemd/system", "/run/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"):
            base = host.paths.p(directory)
            for candidate in (base / template, base / (template + ".d"), base / (name + ".d")):
                if candidate.exists() or candidate.is_symlink():
                    raise DeployError("provision_conflict", f"service template or override {directory}/{candidate.name} has unregistered ownership")
            alternate = base / name
            if alternate != unit and (alternate.exists() or alternate.is_symlink()):
                raise DeployError("provision_conflict", "service unit has an alternate unregistered definition")


def _prepare_instance(host, registry, entry):
    name = entry["name"]
    if not _account(host, entry):
        host.run(["useradd", "--system", "--user-group", "--home-dir", instance_paths(name)["data"], "--no-create-home",
                  "--shell", "/usr/sbin/nologin", "--comment", _marker(entry).replace(":", "="), name])
    for path in (host.paths.opt(name), host.paths.opt(name) / "releases", host.paths.instance_state(name)):
        _mkdir(host, path)
    _mkdir(host, host.paths.data(name), 0o750, name, name)
    # Children of application-owned data are mutable by the running service.
    # Never perform privileged chmod/chown through that tree: even a path
    # checked beforehand could be exchanged for a symlink in between calls.
    host.run(["runuser", "-u", name, "--", "install", "-d", "-m", "0700", "--",
              *[str(host.paths.data(name) / child) for child in
                ("logs", "uploads")]])
    account = _account(host, entry)
    if account:
        entry["allocations"].update(uid=int(account[2]), gid=int(account[3]))
    _mkdir(host, host.paths.p(instance_paths(name)["private"]), 0o700)
    _mkdir(host, host.paths.instance_config(name), 0o750, "root", name)
    path = host.paths.instance_config(name) / "secrets.json"
    if not path.exists():
        if "secrets" in entry["provisioning"]["completed_steps"]:
            raise DeployError("credentials_missing", "Instance credentials disappeared; restore them before retrying.")
        value = {"instance_id": entry["profile"]["instance_id"]}
        value.update({key: secrets.token_urlsafe(48) for key in CREDENTIAL_KEYS})
        atomic_json(path, value, mode=0o600)
    credentials = _credentials(host, entry)
    _step(host, registry, entry, "secrets")
    return credentials


def _provision_environment(host, registry, entry, credentials):
    path = host.paths.instance_config(entry["name"]) / "app.env"
    if path.exists():
        check_path(path)
        if path.stat().st_mode & 0o007:
            raise DeployError("configuration_mode", "Instance environment must not be world-readable.")
    elif "configuration" in entry["provisioning"]["completed_steps"]:
        raise DeployError("configuration_missing", "Server-owned runtime configuration is missing; restore it explicitly.")
    if "configuration" not in entry["provisioning"]["completed_steps"]:
        from runtime_config import stage_service_secrets, select_service_secrets
        from topology import parse_topology
        topology = parse_topology(entry["topology"], registered="sha256" in entry["topology"])
        if topology.schema == 2:
            paths = stage_service_secrets(host, entry, topology, credentials.get("configuration") or {})
            select_service_secrets(host, entry, paths)
        values = runtime_environment(entry, credentials, postgres_port=registry["shared"]["postgresql"]["port"])
        reserve_runtime_storage(registry, entry, values, lambda value: _read_value_file(host, entry, value))
        _journal(host, registry, entry)
        _owned_write(host, path, dump_env(values), 0o640, "root", entry["name"])
    select_runtime_storage(registry, entry, validate_runtime_environment(host, entry),
                           lambda value: _read_value_file(host, entry, value))
    _journal(host, registry, entry)
    _step(host, registry, entry, "configuration")



def _template(tools_dir, name, entry, *, postgres_unit="", memory=None):
    """Render one owned template; caller supplies the registered Foundry cluster unit and the host memory in MiB."""
    content = (Path(tools_dir) / "server" / "templates" / name).read_text()
    if memory is None:
        content = content.replace("Environment=GOMEMLIMIT=@MEMORY_LIMIT@MiB\n", "")
    else:
        content = content.replace("@MEMORY_LIMIT@", str(capacity.http(memory)))
    replacements = {"@MARKER@": _marker(entry), "@SERVICE@": entry["name"], "@DOMAIN@": entry["profile"]["domain"], "@PORT@": str(entry["allocations"]["http_port"])}
    replacements.update(edge_template(entry, Path(tools_dir) / "lib"))
    replacements["@CERTIFICATE_ROOT@"] = certificates.CONFIG_DIR
    replacements["@POSTGRES_UNIT@"] = postgres_unit
    replacements["@REDIS_UNIT@"] = REDIS_UNIT
    replacements["@STATE_DIRECTORY@"] = f"{PREFIX}/apps/{entry['name']}"
    replacements["@RUNTIME_DIRECTORY@"] = f"{PREFIX}/{entry['profile']['instance_id']}"
    replacements["@HTTP_UNIT@"] = next(iter(selected_units(entry, "http").values()))
    replacements.update({"@" + key.upper() + "@": value for key, value in instance_paths(entry["name"]).items()})
    proxy = (Path(tools_dir) / "server/templates/nginx-proxy.conf").read_text().rstrip()
    if "@UPLOAD_LOCATIONS@" in content:
        admission, locations = uploads.nginx(entry, proxy, (Path(tools_dir) / "server/templates/nginx-upload.conf").read_text().rstrip())
        content = content.replace("@UPLOAD_ADMISSION@", admission).replace("@UPLOAD_LOCATIONS@", locations)
    content = content.replace("@PROXY@", proxy.replace("@PROXY_READ_TIMEOUT@", "120s"))
    if "@RESTARTING@" in content:
        # A feature instance closes its site for a release. Its installed site may only be replaced
        # when it equals an earlier rendering, so its text stays as it is.
        feature = is_feature(entry) or entry["profile"].get("schema") == 3
        page = "" if feature else (Path(tools_dir) / "server/templates/nginx-restarting.conf").read_text()
        content = (content.replace("@RESTARTING@\n", "" if feature else "        error_page 502 = @foundry_restarting;\n")
                   .replace("@RESTARTING_PAGE@\n", page))
    replacements["@UPLOAD_WRITE_PATHS@"] = uploads.service_paths(entry)
    if "@UPGRADE_MAP@" in content:
        content = content.replace("@UPGRADE_MAP@", (Path(tools_dir) / "server/templates/nginx-upgrade.conf").read_text().rstrip())
    replacements["@VARIABLE@"] = nginx_variable(entry, "upgrade")
    for key, value in replacements.items():
        content = content.replace(key, value)
    if "[Service]\n" in content:
        from rehearsal_storage import unit_environment
        content = content.replace("[Service]\n", "[Service]\n" + unit_environment(entry))
    return content


def _install_unit(host, registry, entry, tools_dir, *, http_only=False):
    from admission import AdmissionStore
    from feature_lifecycle import load, install_units
    if is_feature(entry):
        # The reconciliation of an interrupted selection installs its units.
        if "deployment_selection" in entry and not AdmissionStore(host, entry["profile"]["instance_id"]).selection_interrupted():
            _, _, inventory, launch = load(host, entry)
            install_units(host, registry, entry, inventory, launch, tools_dir)
        return
    postgres_unit = registry["shared"]["postgresql"]["unit"]
    require(bool(re.fullmatch(r"postgresql@[0-9]+-foundry\.service", postgres_unit)), "postgres_identity", "Only the Foundry PostgreSQL cluster may be a dependency.")
    _unit_checks(host, entry)
    changed = False
    units = instance_units(entry)
    if http_only:
        units = selected_units(entry, "http")
    memory = capacity.memory_mib(host)
    for role, name in units.items():
        unit = host.paths.p(f"/etc/systemd/system/{name}")
        content = _template(tools_dir, f"foundry-{role.role}@.service", entry, postgres_unit=postgres_unit, memory=memory)
        changed = _owned_write(host, unit, content) or changed
    if changed:
        host.run(["systemctl", "daemon-reload"])
    # Lifecycle startup owns enabling; reinstalling units must preserve deliberate stops.


def inspect_host(host):
    """Read public host identity and platform without touching foreign services."""
    registry = host.read_registry(missing=True)
    os_release = _read_system_file(host, "/etc/os-release")
    values = dict(line.split("=", 1) for line in os_release.splitlines() if "=" in line)
    architecture = _text(_probe(host, ["dpkg", "--print-architecture"]))
    return {"schema": 2, "host_id": registry["host_id"] if registry else None,
            "os": values.get("ID", "").strip('"'), "os_version": values.get("VERSION_ID", "").strip('"'),
            "architecture": architecture, "listeners": sorted(_listeners(host))}


def new_registry(host_id, tools_dir):
    """Construct the schema-2 registry before acquiring any runtime resources."""
    metadata = upgrades.protocol(tools_dir)
    checksum = upgrades.tool_bundle(tools_dir)[2]
    from contracts import HOST_PATHS
    return {"schema": REGISTRY_SCHEMA, "layout_version": LAYOUT_VERSION, "host_id": host_id,
            "revision": 1, "created_at": now(), "updated_at": now(), "shared": {}, "projects": {}, "instances": {},
            "tools": {"framework_version": metadata["framework_version"], "generation": metadata["generation"],
                      "bundle_sha256": checksum, "protocol_min": "2.0", "protocol_max": "2.0",
                      "active_path": HOST_PATHS["tools"] + "/tools/" + checksum, "upgrade_operation": None}}


def new_entry(project, profile, topology, port, metadata):
    """Create one canonical allocation record; UID/GID await account creation."""
    entry = identity(project, profile)
    entry["allocations"].update(uid=None, gid=None, http_port=port)
    entry.update(host_id=profile["host"]["host_id"], profile=copy.deepcopy(profile), topology=copy.deepcopy(topology),
        framework_version=metadata["framework_version"], client_generation=metadata["generation"],
        configuration_revision=1, provisioning={"state": "preparing", "completed_steps": []},
        redis_grants={"keys": [], "channels": [], "inventory_sha256": None, "release": None,
                      "configuration_revision": 1, "pending_operation": None},
        certificate={"lineage": profile["domain"], "zone_ref": None, "last_renewal_check_at": None},
        backup={"policy": profile.get("backup_policy", {}), "destination_ref": None, "last_complete_id": None},
        created_at=now(), updated_at=now())
    return entry


def _bootstrap_ports(host, registry, http_port, profile):
    from listeners import public_claims, reserved_wildcard_ports
    ports = {*firewall.HTTP_PORTS, http_port} | reserved_wildcard_ports(host, registry)
    if profile is not None:
        ports.update(claim.socket.port for claim in public_claims(profile))
    return ports


def bootstrap_plan(host, project, profile, tools_dir=None, *, topology):
    """Bind platform, service observations, identity and topology to one digest.

    Service inspect functions are read-only and return public findings before
    any registry or runtime resource is written.
    """
    tools_dir = Path(tools_dir) if tools_dir else Path(__file__).resolve().parents[1]
    validate_project(project)
    validate_profile(profile, project)
    topology = validate_topology(topology, registered="sha256" in topology)
    registry = host.read_registry(missing=True)
    existing = registry["instances"].get(profile["instance_id"]) if registry else None
    from topology import parse_topology, parse_profile
    feature = topology["schema"] == 2
    if feature:
        import feature_maintenance
        parsed = parse_topology({k: v for k, v in topology.items() if k != "sha256"})
        if existing is None or existing["topology"] != topology:
            feature_maintenance.stopped_roles(parsed)
    packages.wait_idle(host)
    snapshot = inspect_host(host)
    require(snapshot["os"] == "ubuntu" and snapshot["os_version"] in {"24.04", "26.04"}, "unsupported_host", "Ubuntu 24.04 or 26.04 is required.")
    require(snapshot["architecture"] == profile["architecture"], "architecture_mismatch", "Profile architecture differs from host.")
    host_id = registry["host_id"] if registry else profile["host"]["host_id"] or str(uuid.uuid4())
    require(profile["host"]["host_id"] in (None, host_id), "host_mismatch", "Host UUID differs from the bound profile.")
    bound = copy.deepcopy(profile)
    bound["host"]["host_id"] = host_id
    registry = registry or new_registry(host_id, tools_dir)
    if existing:
        require(existing["project_id"] == project["id"] and existing["name"] == identity(project, profile)["name"], "identity_mismatch", "Instance UUID belongs to a different identity.")
        require(existing["topology"] == topology, "topology_change_required", "Topology changes require a release plan.")
        require(existing["profile"].get("uploads") == bound.get("uploads") or "configuration" not in existing["provisioning"]["completed_steps"],
                "upload_profile_change", "Upload allocations are fixed once configured; migrate a live instance through a separately reviewed deployment plan.")
        entry = copy.deepcopy(existing)
        entry["profile"] = bound
    else:
        used = {e["allocations"]["http_port"] for e in registry["instances"].values()}
        used.update(snapshot["listeners"])
        from listeners import reserved_wildcard_ports
        used.update(reserved_wildcard_ports(host, registry))
        used.update(claim.socket.port for claim in external_listeners.reservations(
            (bound, *(owner["profile"] for owner in registry["instances"].values()))))
        port = next((p for p in range(PORT_FIRST, PORT_LAST + 1) if p not in used), None)
        require(port is not None, "ports_exhausted", "No free HTTP allocation remains.")
        entry = new_entry(project, bound, topology, port, upgrades.protocol(tools_dir))
    candidate = copy.deepcopy(registry)
    candidate["projects"].setdefault(project["id"], {"slug": project["slug"], "created_at": now()})
    require(candidate["projects"][project["id"]]["slug"] == project["slug"], "identity_mismatch", "Project UUID cannot be silently renamed.")
    candidate["instances"][profile["instance_id"]] = entry
    from contracts import validate_registry
    validate_registry(candidate)
    _account(host, entry)
    for path in entry["allocations"]["paths"].values():
        target = check_path(host.paths.p(path), "directory")
        require(existing is not None or not target.exists(), "provision_conflict", "Unregistered instance path already exists.")
    _site_checks(host, entry)
    if feature:
        from feature_network import capability, package_topology
        capability()
        placed = parse_profile(bound, parsed)
    observations = {"packages": packages.inspect(host, package_topology(parsed), placed) if feature else packages.inspect(host), "postgresql": postgres.inspect(host, registry),
                    "redis": redis_acl.inspect(host, registry), "certificate": certificates.inspect(host, entry)}
    if "uploads" in profile:
        observations["uploads"] = uploads.inspect(host, entry)
    findings = edge_findings(bound, tools_dir / "lib", topology=parsed if feature else None)
    findings.extend({"kind": "change", "code": "external_listeners", "detail": detail}
                    for detail in external_listeners.changes(existing["profile"] if existing else {}, bound))
    try:
        status = firewall.ufw_status(host.run(["ufw", "status"], check=False, timeout=5))
        closed = firewall.closed_http_detail(firewall.http_port_states(host, status))
    except (DeployError, OSError, UnicodeError):
        closed = None
    if closed:
        findings.append({"kind": "warning", "code": firewall.HTTPS_CLOSED, "detail": closed})
    pools = capacity.connections(candidate)
    if pools and pools["possible"] > pools["accepted"]:
        findings.append({"kind": "warning", "code": "database_connections", "detail":
                         f"The http, worker and scheduler roles of all instances on this server can open {pools['possible']} database "
                         f"connections with the default pool size, and PostgreSQL accepts {pools['accepted']}. Under load it can refuse "
                         "connections. ACTION=capacity can raise the number when earlier tools sized this server or it has more memory now. "
                         "It is refused while a feature instance is on the server. Otherwise place fewer instances on this server."})
    if feature:
        import feature_network
        if existing and "deployment_selection" in existing:
            from feature_lifecycle import refuse
            if (existing["profile"] != bound or observations["packages"]["missing"] or
                    not _ready_configuration(host, registry, entry, tools_dir)):
                refuse("reprovisioning a selected feature instance")
        feature_network.checked_boot_files(host, tools_dir, registry["tools"]["bundle_sha256"])
        observations["network"] = feature_network.plan(host, parsed, placed, observations["packages"], entry=entry)
        findings.append({"kind": "change", "code": "feature_network_prerequisites",
                         "detail": "Install the stream include, closed HTTP gate and pre-nginx boot coordinator; new nginx uses its pristine reviewed package configuration. Public TCP adoption reloads UFW and closes other feature runtime allows; they require their own healthy restart to reopen.",
                         "persistent_projection": observations["network"]["persistent_projection"]})
    if feature:
        from runtime_config import service_secret_requirements, service_secret_snapshot
        observations["required_service_secrets"] = service_secret_requirements(parsed, placed,
            service_secret_snapshot(host, entry) if existing else {})
    upgrade = upgrades.tools_upgrade(host, registry, tools_dir)
    if upgrade and upgrade["from_digest"] is not None:
        findings.append({"kind": "stop", "code": "host_upgrade_required", "detail": "Apply a separate reviewed tool upgrade first."})
    # Bind package effects and configuration, not background activity during review.
    package_observation = packages.stable_observation(host, observations["packages"])
    ports = _bootstrap_ports(host, registry, entry["allocations"]["http_port"], placed if feature else None)
    digest_input = {"host": {k: v for k, v in snapshot.items() if k != "listeners"},
                    "http_port": entry["allocations"]["http_port"],
                    "listener_occupancy": {str(port): port in snapshot["listeners"] for port in sorted(ports)},
                    "profile": bound, "topology": topology, "project": project,
                    "revision": registry["revision"], "observations": {**observations, "packages": package_observation},
                    "bundle": upgrades.tool_bundle(tools_dir)[2]}
    token = hashlib.sha256(json.dumps(digest_input, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    if feature:
        import listeners
        # Informational DNS is outside the approved host-effect preconditions.
        observations["dns"] = [listeners.external_dns(binding, listeners.observe_dns(binding)) for _, binding in placed.listeners]
    return {"ok": not upgrade or upgrade["from_digest"] is None, "host": snapshot, "host_id": host_id, "entry": entry,
            "findings": findings, "observations": observations, "plan_token": token}


def _ready_configuration(host, registry, entry, tools_dir):
    """An acknowledged bootstrap is unchanged only while its owned files match."""
    if "site" not in entry["provisioning"]["completed_steps"]:
        return False
    if entry["topology"]["schema"] == 2:
        from feature_network import bootstrap_ready
        return "certificate" in entry["provisioning"]["completed_steps"] and bootstrap_ready(
            host, entry, tools_dir, registry["tools"]["bundle_sha256"])
    unit = registry["shared"].get("postgresql", {}).get("unit", "")
    memory = capacity.memory_mib(host)
    for role, name in instance_units(entry).items():
        path = host.paths.p(f"/etc/systemd/system/{name}")
        if not path.exists() or path.read_text() != _template(tools_dir, f"foundry-{role.role}@.service", entry,
                                                              postgres_unit=unit, memory=memory):
            return False
    site = host.paths.p(f"/etc/nginx/sites-available/{PREFIX}-{entry['name']}.conf")
    enabled = host.paths.p(f"/etc/nginx/sites-enabled/{PREFIX}-{entry['name']}.conf")
    return (site.exists() and site.read_text() == _template(tools_dir, "nginx-https.conf", entry)
            and enabled.is_symlink() and os.readlink(enabled) == f"../sites-available/{PREFIX}-{entry['name']}.conf")


def _ensure_nginx(host, registry):
    shared = registry.setdefault("shared", {})
    if host.run(["systemctl", "is-active", "--quiet", "nginx"], check=False).returncode == 0:
        shared.setdefault("nginx", {"owner": "external", "installed_by_foundry": False})["unit"] = "nginx.service"
        return
    claim = shared.get("nginx", {})
    require(claim.get("owner") == "foundry" and claim.get("installed_by_foundry") is True,
            "nginx_inactive", "An existing inactive nginx service must be started by its administrator.")
    claim["unit"] = "nginx.service"
    host.run(["nginx", "-t", "-q"])
    packages.authorize_default_activation(host, "nginx.service", registry["shared"]["nginx"])
    host.run(["systemctl", "enable", "--now", "nginx"])
    require(host.run(["systemctl", "is-active", "--quiet", "nginx"], check=False).returncode == 0,
            "nginx_inactive", "The newly installed nginx service did not become active.")


def _install_site(host, registry, entry, tools_dir, *, certificate_ready=False):
    """Use owned DNS-01 issuance before publishing this instance's owned HTTPS site."""
    _site_checks(host, entry)
    _ensure_nginx(host, registry)
    if not certificate_ready:
        certificates.provision(host, registry, entry)
    name = entry["name"]
    site = host.paths.p(f"/etc/nginx/sites-available/{PREFIX}-{name}.conf")
    enabled = host.paths.p(f"/etc/nginx/sites-enabled/{PREFIX}-{name}.conf")
    _mkdir(host, site.parent)
    _mkdir(host, enabled.parent)
    previous = site.read_bytes() if site.exists() else None
    existed = enabled.is_symlink()
    if "site" in entry["provisioning"]["completed_steps"]:
        entry["provisioning"]["completed_steps"].remove("site")
    entry["provisioning"]["state"] = "preparing"
    _journal(host, registry, entry)
    content = _template(tools_dir, "nginx-https.conf", entry)
    if entry["topology"]["schema"] == 2:
        from feature_network import closed_http
        content = closed_http(entry, content)
    changed = _owned_write(host, site, content)
    if not existed:
        enabled.symlink_to(f"../sites-available/{PREFIX}-{name}.conf")
    if not _ok(_probe(host, ["nginx", "-t", "-q"])):
        if previous is None:
            site.unlink()
        else:
            _owned_write(host, site, previous)
        if not existed:
            enabled.unlink()
        raise DeployError("nginx_invalid", "nginx rejected the site; prior file restored.")
    if changed or not existed or "site" not in entry["provisioning"]["completed_steps"]:
        host.run(["systemctl", "reload", "nginx"])


def bootstrap_apply(host, project, profile, tools_dir, plan_token=None, *, topology, private_secrets=None):
    """Replan under the host lock, then call service owners in dependency order."""
    require(profile["host"]["host_id"] is not None, "host_binding_required", "Persist the proposed host UUID before apply.")
    with host.lock("host"):
        packages.wait_idle(host)
        plan = bootstrap_plan(host, project, profile, tools_dir, topology=topology)
        require(plan["ok"] and not any(item.get("kind") == "stop" for item in plan["findings"]),
                "bootstrap_blocked", "Bootstrap plan contains blocking findings.")
        require(isinstance(plan_token, str) and secrets.compare_digest(plan_token, plan["plan_token"]), "plan_changed", "Review a fresh bootstrap plan.")
        with host.lock(profile["instance_id"]):
            _ensure_roots(host)
            registry = host.read_registry(missing=True) or new_registry(profile["host"]["host_id"], tools_dir)
            entry = plan["entry"]
            existing = registry["instances"].get(profile["instance_id"])
            prepared = {"secrets", "bootstrap_secrets", "database", "redis", "configuration", "backup", "unit", "certificate"}
            if (existing == entry and prepared.issubset(entry["provisioning"]["completed_steps"])
                    and not plan["observations"]["packages"].get("missing")
                    and all(plan["observations"][key].get("state") == "ready" for key in ("postgresql", "redis", "certificate"))
                    and registry["tools"]["bundle_sha256"] == upgrades.tool_bundle(tools_dir)[2]):
                validate_runtime_environment(host, entry)
                initialize_bootstrap_secrets(host, entry, private_secrets or {})
                files_ready = _ready_configuration(host, registry, entry, tools_dir)
                unchanged = files_ready and entry["provisioning"]["state"] == "ready"
                if not files_ready:
                    try:
                        if entry["topology"]["schema"] == 2:
                            import feature_network
                            feature_network.prepare(host, entry, plan["observations"]["network"], tools_dir,
                                                    registry["tools"]["bundle_sha256"])
                        _install_unit(host, registry, entry, tools_dir)
                        _install_site(host, registry, entry, tools_dir, certificate_ready=True)
                        _step(host, registry, entry, "site")
                    except (DeployError, OSError, ValueError):
                        entry["provisioning"]["state"] = "failed"
                        _journal(host, registry, entry)
                        raise
                if not unchanged:
                    entry["provisioning"]["state"] = "ready"
                    _journal(host, registry, entry)
                pruned_tools = upgrades.prune_tools(host, registry["tools"]["bundle_sha256"])
                return {"ok": True, "unchanged": unchanged, "host_id": registry["host_id"],
                        "instance": entry["name"], "provisioning": "ready", **pruned_tools}
            tools = upgrades.install_tools(host, registry, tools_dir)
            registry["projects"].setdefault(project["id"], {"slug": project["slug"], "created_at": now()})
            _journal(host, registry, entry)
            try:
                missing_packages = plan["observations"]["packages"].get("missing", [])
                if "nginx" in missing_packages and "nginx" not in registry["shared"]:
                    registry["shared"]["nginx"] = {"owner": "foundry", "installed_by_foundry": True, "unit": "nginx.service"}
                    _journal(host, registry, entry)
                if entry["topology"]["schema"] == 2:
                    packages.install_missing(host, missing_packages, reviewed=plan["observations"]["packages"])
                else:
                    packages.install_missing(host, missing_packages)
                postgres.prepare(host, registry)
                redis_acl.prepare(host, registry)
                reserved_ports.install(host, registry)
                _prepare_instance(host, registry, entry)
                uploads.provision(host, entry)
                credentials = initialize_bootstrap_secrets(host, entry, private_secrets if private_secrets is not None else getattr(host, "secrets", {}))
                _step(host, registry, entry, "bootstrap_secrets")
                postgres.provision(host, registry, entry, credentials)
                redis_acl.provision(host, registry, entry, credentials)
                _provision_environment(host, registry, entry, credentials)
                backup.configure(host, registry, entry)
                _step(host, registry, entry, "backup")
                _install_unit(host, registry, entry, tools_dir)
                _step(host, registry, entry, "unit")
                if entry["topology"]["schema"] == 2:
                    import feature_network
                    feature_network.prepare(host, entry, plan["observations"]["network"], tools_dir,
                                            registry["tools"]["bundle_sha256"])
                _install_site(host, registry, entry, tools_dir)
                _step(host, registry, entry, "site")
                entry["provisioning"]["state"] = "ready"
                _journal(host, registry, entry)
                return {"ok": True, "host_id": registry["host_id"], "instance": entry["name"],
                        "provisioning": "ready", "removed_bundles": tools["removed_bundles"],
                        "removed_upgrade_journals": tools["removed_upgrade_journals"],
                        **({"retention": tools["retention"]} if "retention" in tools else {})}
            except (DeployError, OSError, ValueError):
                entry["provisioning"]["state"] = "failed"
                _journal(host, registry, entry)
                raise
