"""Read-only host reporting. Never include configuration, command output or logs."""

from __future__ import annotations

from collections.abc import Callable
from dataclasses import asdict, dataclass
import datetime as dt
import ipaddress
import os
import re
import shutil
import socket
import ssl
import time
import urllib.error
import urllib.request
import capacity
import firewall
import maintenance

from contracts import BACKUP_FRESH_SECONDS, BACKUP_POLICY, DeployError, INSTANCE_STATUSES, PREFIX, SCHEMA, SLUG_PATTERN, check_path, instance_paths, is_feature, now, parse_json, valid_uuid
from topology import instance_units, selected_units
from contracts import unit_selection_identities
from release import MIGRATION_REPORT_TIMEOUT, enabled_roles, readiness_body, service as role_service
from host import CommandTimeout, OperationTimeout as ReportBudgetExceeded, wall_clock_budget

REPORT_SCHEMA = 2
CHECK_TIMEOUT = 1.0
REPORT_BUDGET = 15.0
MAX_INSTANCES = 256
MAX_FAILED_UNITS = 32
PUBLIC_PORTS = firewall.PUBLIC_PORTS
RESOURCE_LOW_PERCENT = 10
DISK_LOW_BYTES = 2 * 1024 ** 3
CERTIFICATE_EXPIRING_SECONDS = 14 * 24 * 60 * 60
SUPERSEDED_BACKUP = ("The configuration changed after the last complete backup, so a restore would bring back earlier settings. "
                     "The next scheduled backup clears this, or run ACTION=backup-run make deploy.")
DOMAIN = re.compile(r"(?=.{1,253}\Z)[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?\Z")



def problem(problems, code, instance=None, *, detail=None):
    item = {"code": code}
    if instance:
        item["instance_id"] = instance
    if detail:
        item["detail"] = detail
    if item not in problems:
        problems.append(item)


def string(value, maximum=256):
    return value if isinstance(value, str) and len(value) <= maximum and not any(ord(c) < 32 for c in value) else None


def integer(value):
    return value if isinstance(value, int) and not isinstance(value, bool) and value >= 0 else None


def identifier(value):
    return value if valid_uuid(value) else None


def release(value):
    if not isinstance(value, dict):
        return None
    # The release manifest is extensible. Explicitly select public report fields.
    return {key: string(value.get(key)) for key in ("version", "commit", "tree_state", "built_at", "architecture")}


def attempt(value):
    if not isinstance(value, dict):
        return None
    result = {key: string(value.get(key)) for key in ("id", "action", "release", "started_at", "finished_at", "outcome", "phase")}
    # Failure details may contain command diagnostics; publish only the machine code.
    error = value.get("error")
    code = error
    result["error_code"] = code if isinstance(code, str) and len(code) <= 128 and re.fullmatch(r"[a-z][a-z0-9_]*", code) else None
    return result


def remaining(deadline, limit=CHECK_TIMEOUT):
    budget = deadline - time.monotonic()
    if budget <= 0:
        raise ReportBudgetExceeded("report budget exhausted")
    return min(limit, budget)


def probe(host, arguments, deadline, problems, code, check=True):
    """Run one read-only probe, keeping command failures out of the report."""
    try:
        return host.run(arguments, timeout=remaining(deadline), check=check)
    except ReportBudgetExceeded:
        raise
    except Exception:
        if code is not None:
            problem(problems, code)
        return None


def failed_units(host, problems, deadline):
    result = probe(host, ["systemctl", "list-units", "--state=failed", "--all", "--no-legend", "--plain"],
                   deadline, problems, "failed_units_unavailable")
    if result is None:
        return None
    units = []
    for line in result.stdout.splitlines():
        columns = line.split()
        if not columns:
            continue
        name = string(columns[0])
        if name is None:
            continue
        units.append(name)
        if len(units) == MAX_FAILED_UNITS:
            break
    if units:
        problem(problems, "units_failed")
    return units


def loopback(address):
    try:
        # ss prints systemd-resolved's stub listener as 127.0.0.53%lo.
        parsed = ipaddress.ip_address(address.split("%", 1)[0])
    except ValueError:
        return False
    if isinstance(parsed, ipaddress.IPv6Address) and parsed.ipv4_mapped:
        return parsed.ipv4_mapped.is_loopback
    return parsed.is_loopback


def listener_problem(problems, finding):
    identity = {key: finding[key] for key in ("transport", "family", "address", "port")}
    if any(item.get("code") == "unexpected_public_listener" and item.get("socket") == identity for item in problems):
        return
    problems.append({"code": "unexpected_public_listener", "socket": identity,
                     "detail": f"{identity['transport']} [{identity['address']}]:{identity['port']}; processes: "
                               + ", ".join(finding.get("processes", ["unknown"]))})


def external_network(host, registry, problems):
    """The declared listeners of services that Foundry does not manage, or None when they could not be observed."""
    import external_listeners
    observed = checked(problems, "external_listeners_unavailable", None, external_listeners.observe, host, registry)
    for finding in observed.findings if observed else ():
        problem(problems, finding["code"], finding["instance_id"], detail=finding["detail"])
    return observed


def network(host, problems, deadline, *, claims=(), confined=(), external=None, observed_network=None):
    import listeners as socket_owners
    from dataclasses import asdict
    result = observed_network if observed_network is not None else {}
    result.update(public_listeners=None, firewall=None, http_ports=None)
    observed = []
    for family in (4, 6):
        response = probe(host, ["ss", "-H", "-ltnp", "-" + str(family)], deadline, problems, "network_unavailable")
        if response is None:
            observed = None
            break
        try:
            observed.extend(socket_owners.parse_sockets(response.stdout, "tcp", family))
        except (DeployError, ValueError):
            problem(problems, "network_unavailable")
            observed = None
            break
    listeners = None
    if observed is not None:
        ports = set()
        for item in observed:
            identity, pids = item.socket, set(item.pids)
            if loopback(identity.address):
                continue
            if pids and any(s.socket == identity and pids <= set(s.pids) for s in confined):
                continue
            ports.add(identity.port)
            if (identity.port not in PUBLIC_PORTS and not any(c.socket == identity for c in claims)
                    and not (external is not None and external.accepts(item))):
                listener_problem(problems, {**asdict(identity),
                    "processes": socket_owners.process_names(socket_owners.socket_processes(host, pids))})
        listeners = sorted(ports)
    result["public_listeners"] = listeners
    if os.geteuid() == 0:
        # The status and both families share one local command budget.
        firewall_deadline = time.monotonic() + CHECK_TIMEOUT

        def time_left():
            report_left = remaining(deadline)
            local_left = firewall_deadline - time.monotonic()
            if local_left <= 0:
                raise CommandTimeout("command_unavailable", "Firewall probe exceeded its command budget.")
            return min(local_left, report_left)

        status = probe(host, ["ufw", "status"], deadline, problems, None, check=False)
        result["firewall"] = firewall.ufw_status(status)
        result["http_ports"] = firewall.http_port_states(host, result["firewall"], time_left=time_left)
    return result


def ssh(host, problems, deadline):
    result = {"password_authentication": None, "root_login": None}
    if os.geteuid() != 0:
        return result
    response = probe(host, ["sshd", "-T"], deadline, problems, None, check=False)
    if response is None or response.returncode != 0:
        return result
    for line in response.stdout.splitlines():
        fields = line.split(None, 1)
        if len(fields) != 2:
            continue
        key, value = fields[0], fields[1].strip()
        if key == "passwordauthentication":
            if value == "yes":
                result["password_authentication"] = True
            elif value == "no":
                result["password_authentication"] = False
        elif key == "permitrootlogin":
            result["root_login"] = string(value)
    if result["password_authentication"] is True:
        problem(problems, "ssh_password_login")
    return result


def certificate_problems(problems, instance_id, value):
    if not isinstance(value, dict):
        return
    if value.get("status") == "invalid":
        problem(problems, "certificate_invalid", instance_id)
        return
    if value.get("status") != "valid":
        return
    expires_at = value.get("expires_at")
    if not isinstance(expires_at, str):
        return
    try:
        expires = dt.datetime.fromisoformat(expires_at.replace("Z", "+00:00"))
    except ValueError:
        return
    if expires.tzinfo is None:
        return
    if expires - dt.datetime.now(dt.timezone.utc) < dt.timedelta(seconds=CERTIFICATE_EXPIRING_SECONDS):
        problem(problems, "certificate_expiring", instance_id)


def services_document(observations):
    """Keep singleton service rows; group numbered copies below their role."""
    grouped = {}
    for identity, observation in observations.items():
        grouped.setdefault(identity.role, []).append((identity, observation))
    return {role: rows[0][1] if len(rows) == 1 and rows[0][0].ordinal == 1 else
            {"copies": [{"ordinal": identity.ordinal, **observation} for identity, observation in
                        sorted(rows, key=lambda row: row[0].ordinal)]}
            for role, rows in grouped.items()}


def copy_runtime(host, inventory, identity, item, deadline):
    """Observe one copy under the report's shared deadline; never probe a hold."""
    import admission
    import services
    from contracts import HelperInvocation, canonical_digest, record_document, require
    observed = role_service(host, inventory.units[identity], timeout=remaining(deadline))
    process = observed.get("process")
    result = {"process": {"pid": integer(int(observed["MainPID"])) if str(observed.get("MainPID", "")).isdigit() else None,
                          "start_ticks": int(process["start"]) if process and str(process.get("start", "")).isdigit() else None,
                          "invocation_id": string(observed.get("InvocationID"), 32),
                          "executable": string(observed.get("exe"), 4096)},
              "admission": "unverified", "readiness": {"status": "unverified", "ready": None}}
    if item.get("held"):
        result.update(admission="held", readiness={"status": "held", "ready": None})
        return result
    if observed.get("ActiveState") != "active":
        result.update(admission="inactive", readiness={"status": "inactive", "ready": False})
        return result
    try:
        store = admission.AdmissionStore(host, identity.instance_id)
        invocation_id = observed.get("InvocationID")
        require(isinstance(invocation_id, str) and re.fullmatch(r"[a-f0-9]{32}", invocation_id),
                "admission_invocation", "Missing copy invocation identity.")
        invocation = admission.read_owned(host, store.runtime / "admitted" / identity.record_key / (invocation_id + ".json"), HelperInvocation.parse)
        require(invocation.unit == identity and str(invocation.process.pid) == observed.get("MainPID")
                and admission.executor_alive(host, invocation.process)
                and invocation.unit_spec_sha256 == canonical_digest(record_document(inventory.specs[identity])),
                "admission_invocation", "Copy admission differs from its process.")
        with store.preparation(invocation):
            result["admission"] = "admitted"
    except (DeployError, OSError):
        pass
    from release import _matches_executable
    if services.readiness_probe(inventory.roles[identity.role]) is None:
        result["readiness"] = {"status": "missing_probe", "ready": None}
    else:
        ready = (result["admission"] == "admitted" and
                 _matches_executable(observed, host.paths.p(inventory.specs[identity].executable)) and
                 services.probe(host, inventory, identity, min(deadline, time.monotonic() + CHECK_TIMEOUT)))
        result["readiness"] = {"status": "ready" if ready else "failed", "ready": ready}
    return result


def copy_report_details(host, entry, observations, selected, network, problems, deadline):
    import services
    from dataclasses import asdict
    multi = {identity.role for identity in observations if identity.ordinal > 1}
    inventory = selected[2] if selected else None
    for identity, item in observations.items():
        if identity.role not in multi:
            continue
        item.update(enabled=item.get("enabled"), held=item.get("held"), admission=None, process=None,
                    readiness=None, listeners=None, confinement=None, shared_directories=None, persistent_state_paths=None)
        # While an operation changes the copies, the registry can still name one that the selection dropped.
        if inventory is None or identity not in inventory.specs:
            continue
        role = inventory.roles[identity.role]
        paths = services.ServicePaths.for_unit(identity, inventory.resolution.id, role)
        item["persistent_state_paths"] = [paths.state]
        item["shared_directories"] = [asdict(grant) for grant in inventory.specs[identity].bindings.shared_directories]
        item["resource_limits"] = asdict(role.limits) if hasattr(role, "limits") else None
        if network is not None:
            item["listeners"] = [row for row in (*network.get("listeners", ()), *network.get("private_listeners", ()))
                                 if row["role"] == identity.role and row.get("ordinal", 1) == identity.ordinal]
            item["listeners"].extend({"role": endpoint.role, "ordinal": endpoint.ordinal,
                                      "listener": endpoint.listener, "transport": "unix", "path": endpoint.path,
                                      "visibility": "private"}
                                     for endpoint in inventory.resolution.unix_endpoints
                                     if (endpoint.role, endpoint.ordinal) == (identity.role, identity.ordinal))
            item["confinement"] = next((row for row in network.get("confinement", ())
                                        if row["role"] == identity.role and row.get("ordinal", 1) == identity.ordinal), None)
        runtime = checked(problems, "copy_runtime_unverified", identity.instance_id, copy_runtime,
                          host, inventory, identity, item, deadline)
        if runtime:
            item.update(runtime)
            if runtime["readiness"]["status"] in ("failed", "missing_probe", "unverified"):
                problem(problems, "copy_readiness_unverified", identity.instance_id,
                        detail=f"{identity.record_key} is not verified ready.")


SHARED_SERVICES = ("postgresql", "redis", "nginx")


def _shared_service_ready(name, record, registry):
    if "state" in record:
        return record.get("state") == "ready"
    if name == "nginx" and record.get("installed_by_foundry") is True:
        instances = registry.get("instances") if isinstance(registry, dict) else None
        if isinstance(instances, dict):
            return any(
                isinstance(entry, dict) and isinstance(entry.get("provisioning"), dict)
                and (entry["provisioning"].get("state") == "ready"
                     or "site" in (entry["provisioning"].get("completed_steps") or ()))
                for entry in instances.values()
            )
    return True


def observe_shared_services(host, registry, deadline, problems, *, observed=None):
    """Observe registered shared units in place, keeping partial rows on timeout."""
    if observed is None:
        observed = dict.fromkeys(SHARED_SERVICES)
    shared = registry.get("shared") if isinstance(registry, dict) else None
    if not isinstance(shared, dict):
        return observed
    for name in SHARED_SERVICES:
        record = shared.get(name)
        unit = string(record.get("unit")) if isinstance(record, dict) else None
        if not unit:
            continue
        try:
            item = service(host, unit, deadline)
        except ReportBudgetExceeded:
            raise
        except Exception:
            problem(problems, "shared_service_check_unavailable",
                    detail=f"{name} ({unit}) status could not be verified.")
            continue
        observed[name] = item
        if not _shared_service_ready(name, record, registry):
            continue
        active = item.get("active")
        if active in ("inactive", "failed"):
            substate = item.get("substate")
            state = f"{active} ({substate})" if substate else active
            problem(problems, "shared_service_inactive",
                    detail=f"{name} ({unit}) is {state}.")
    return observed


def service(host, unit, deadline):
    values = role_service(host, unit, timeout=remaining(deadline))
    active = values.get("ActiveState")
    substate = values.get("SubState")
    load = values.get("LoadState")
    if load not in {"stub", "loaded", "not-found", "bad-setting", "error", "merged", "masked"}:
        raise ValueError("invalid unit load status")
    if active not in {"active", "inactive", "failed", "activating", "deactivating", "reloading", "maintenance", "refreshing"}:
        raise ValueError("invalid service status")
    pid = values.get("MainPID")
    restarts = values.get("NRestarts")
    return {"load": load, "active": active, "substate": string(substate, 64),
            "main_pid": int(pid) if isinstance(pid, (str, int)) and str(pid).isdigit() else None,
            "restarts": int(restarts) if isinstance(restarts, (str, int)) and str(restarts).isdigit() else None,
            "exe": string(values.get("exe"), 4096)}


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def readiness(port, deadline):
    if not isinstance(port, int) or isinstance(port, bool) or not 1024 <= port <= 65535:
        raise ValueError("invalid port")
    # Never honor operator proxy variables or follow a redirect off loopback.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    request = urllib.request.Request(f"http://127.0.0.1:{port}/health/ready", method="GET")
    try:
        with opener.open(request, timeout=remaining(deadline)) as response:
            payload = response.read(4097)
            try:
                body = parse_json(payload) if len(payload) <= 4096 else None
                ready = readiness_body(body)
            except (DeployError, ValueError, UnicodeError):
                ready = False
            return {"ready": response.status == 200 and ready, "http_status": response.status}
    except urllib.error.HTTPError as error:
        return {"ready": False, "http_status": error.code}


def certificate(domain, deadline):
    if not domain:
        return {"status": "unconfigured", "expires_at": None}
    if not isinstance(domain, str) or not DOMAIN.fullmatch(domain):
        raise ValueError("invalid domain")
    context = ssl.create_default_context()
    try:
        with socket.create_connection(("127.0.0.1", 443), timeout=remaining(deadline)) as connection:
            connection.settimeout(remaining(deadline))
            with context.wrap_socket(connection, server_hostname=domain) as tls:
                expires = ssl.cert_time_to_seconds(tls.getpeercert()["notAfter"])
                return {"status": "valid", "expires_at": dt.datetime.fromtimestamp(expires, dt.timezone.utc).isoformat(timespec="seconds").replace("+00:00", "Z")}
    except ssl.SSLCertVerificationError:
        return {"status": "invalid", "expires_at": None}


def resources(host, problems, result):
    result["cpu_count"] = os.cpu_count()
    try:
        result["load_average"] = list(os.getloadavg())
    except ReportBudgetExceeded:
        raise
    except (AttributeError, OSError):
        problem(problems, "load_unavailable")
    try:
        memory = {}
        for line in host.paths.p("/proc/meminfo").read_text().splitlines():
            key, value = line.split(":", 1)
            if key in {"MemTotal", "MemAvailable"}:
                memory[key] = int(value.strip().split()[0]) * 1024
        result["memory_total_bytes"] = memory["MemTotal"]
        result["memory_available_bytes"] = memory["MemAvailable"]
    except ReportBudgetExceeded:
        raise
    except (OSError, ValueError, KeyError, IndexError):
        problem(problems, "memory_unavailable")
    try:
        disk = shutil.disk_usage(host.paths.p("/"))
        result["disk_total_bytes"], result["disk_available_bytes"] = disk.total, disk.free
    except ReportBudgetExceeded:
        raise
    except OSError:
        problem(problems, "disk_unavailable")
    try:
        result["uptime_seconds"] = int(float(host.paths.p("/proc/uptime").read_text().split()[0]))
    except ReportBudgetExceeded:
        raise
    except (OSError, ValueError, IndexError):
        problem(problems, "uptime_unavailable")
    memory_total = result.get("memory_total_bytes")
    memory_available = result.get("memory_available_bytes")
    if memory_total and memory_available is not None and memory_available * 100 < memory_total * RESOURCE_LOW_PERCENT:
        problem(problems, "memory_low")
    disk_total = result.get("disk_total_bytes")
    disk_available = result.get("disk_available_bytes")
    if disk_total and disk_available is not None and (disk_available < DISK_LOW_BYTES
                                                      or disk_available * 100 < disk_total * RESOURCE_LOW_PERCENT):
        problem(problems, "disk_low")
    return result


def _effective_renewal(host, entry, profile):
    """Unprivileged readers cannot see private network claims; legacy reports stay unchanged."""
    import certificates
    try:
        return certificates.network_renewal_status(host, entry)
    except PermissionError:
        if profile.get("listeners"):
            raise
        return None


def _format_timeout_seconds(seconds: float) -> str:
    value = float(seconds)
    return str(int(value)) if value.is_integer() else str(value)


def _migration_problem_detail(error: Exception) -> str:
    if isinstance(error, CommandTimeout):
        seconds = _format_timeout_seconds(MIGRATION_REPORT_TIMEOUT)
        return (f"The probe exceeded its {seconds}-second limit. "
                "Run ACTION=migrate-status to see how long the command takes.")
    return "Run ACTION=migrate-status to see why."


def checked(problems, code, instance_id, function, *args,
            detail: str | Callable[[Exception], str | None] | None = None):
    try:
        return function(*args)
    except ReportBudgetExceeded:
        raise
    except (DeployError, OSError, ValueError, KeyError) as error:
        resolved = detail(error) if callable(detail) else detail
        problem(problems, code, instance_id, detail=resolved)
        return None


def backup_freshness(entry, problems, instance_id):
    """Project only the recorded backup state; never probe a repository."""
    value = entry.get("backup") if isinstance(entry.get("backup"), dict) else {}
    bundle = value.get("database") if isinstance(value.get("database"), dict) else {}
    point = bundle.get("database_point") if isinstance(bundle.get("database_point"), dict) else {}
    keys = bundle.get("key_archive") if isinstance(bundle.get("key_archive"), dict) else {}
    complete_at = string(value.get("last_complete_at"), 64)
    revision = bundle.get("configuration_revision")
    components_complete = bundle.get("status") == point.get("status") == keys.get("status") == "complete"
    components_valid = components_complete and revision == entry.get("configuration_revision")
    if components_valid:
        try:
            completed = dt.datetime.fromisoformat(point["completed_at"].replace("Z", "+00:00"))
            if completed.tzinfo is None or completed > dt.datetime.now(dt.timezone.utc):
                raise ValueError("invalid component timestamp")
            complete_at = completed.isoformat()
        except (KeyError, TypeError, ValueError, AttributeError):
            components_valid = False
            problem(problems, "backup_state_invalid", instance_id)
    age = None
    if complete_at:
        try:
            completed = dt.datetime.fromisoformat(complete_at.replace("Z", "+00:00"))
            if completed.tzinfo is None:
                raise ValueError("completion timestamp lacks timezone")
            elapsed = (dt.datetime.now(dt.timezone.utc) - completed).total_seconds()
            if elapsed < 0:
                raise ValueError("completion timestamp is in the future")
            age = int(elapsed)
        except ValueError:
            complete_at = None
            problem(problems, "backup_state_invalid", instance_id)
    policy = value.get("policy") if isinstance(value.get("policy"), dict) else {}
    public_policy = {key: integer(policy.get(key)) for key in BACKUP_POLICY}
    configured = bool(value.get("destination_ref"))
    complete_id = string(value.get("last_complete_id"))
    recent = bool(complete_id) and age is not None and age < BACKUP_FRESH_SECONDS
    fresh = recent and components_valid if configured else None
    outcome = value.get("last_attempt_outcome")
    allowed_outcomes = {"complete", "succeeded", "failed", "running", "unknown"}
    outcome = outcome if isinstance(outcome, str) and outcome in allowed_outcomes else None
    drill_outcome = value.get("restore_drill_outcome")
    drill_outcome = drill_outcome if isinstance(drill_outcome, str) and drill_outcome in allowed_outcomes else None
    if configured and not fresh:
        # Its age does not explain why a recent and complete backup is stale.
        superseded = recent and components_complete and type(revision) is int and revision != entry.get("configuration_revision")
        problem(problems, "backup_stale", instance_id, **({"detail": SUPERSEDED_BACKUP} if superseded else {}))
    if configured and not complete_id:
        problem(problems, "backup_missing", instance_id,
                detail="No completed backup. Run ACTION=backup-run BACKUP_KIND=full make deploy.")
    if outcome == "failed":
        problem(problems, "backup_failed", instance_id)
    return {"last_complete_id": complete_id, "last_complete_at": complete_at,
            "last_attempt_outcome": outcome, "age_seconds": age, "fresh": fresh,
            "retention_policy": public_policy, "last_restore_drill_at": string(value.get("last_restore_drill_at"), 64),
            "restore_drill_outcome": drill_outcome}


def instance_report(host, entry, deadline, problems, *, payload_rows, host_claims=(), host_confinement=None, host_external=None, https_closed=None):
    name = entry.get("name")
    instance_id = identifier(entry.get("profile", {}).get("instance_id"))
    if not isinstance(name, str) or len(name) > 31 or not SLUG_PATTERN.fullmatch(name) or not instance_id:
        problem(problems, "instance_identity_invalid")
        return None
    profile = entry.get("profile") if isinstance(entry.get("profile"), dict) else {}
    provisioning = entry.get("provisioning") if isinstance(entry.get("provisioning"), dict) else {}
    state = None
    try:
        state = host.load_state(entry)
        if not isinstance(state, dict) or state.get("instance_id") != instance_id or state.get("schema") != SCHEMA:
            raise ValueError("state identity mismatch")
    except ReportBudgetExceeded:
        raise
    except Exception:
        # Host errors are deliberately not rendered: their text can carry paths/diagnostics.
        problem(problems, "instance_state_unavailable", instance_id)
        state = {}
    recorded_status = state.get("status")
    if recorded_status not in INSTANCE_STATUSES:
        recorded_status = "unknown"
        problem(problems, "instance_status_unknown", instance_id)
    rehearsal = provisioning.get("state") == "rehearsal"
    http, expected_unit = next(iter(selected_units(entry, "http").items()))
    unit_status = checked(problems, "service_check_unavailable", instance_id, service, host, expected_unit, deadline)
    topology = {role: {"unit": unit, "state": checked(problems, "service_check_unavailable", instance_id, service, host, unit, deadline)}
                for role, unit in instance_units(entry).items() if role != http and (not rehearsal or profile.get("schema") == 3)}
    topology[http] = {"unit": expected_unit, "state": unit_status}
    held = set()
    selected = None
    if "deployment_selection" in entry:
        from feature_maintenance import active_holds
        from feature_lifecycle import load
        selected = checked(problems, "runtime_selection_unavailable", instance_id, load, host, entry)
        observed_holds = checked(problems, "maintenance_hold_unavailable", instance_id,
                                 active_holds, host, entry, selected[2]) if selected else None
        held = set(observed_holds or unit_selection_identities(instance_id, entry["deployment_selection"].get("maintenance_holds", ())))
        enabled = checked(problems, "service_enablement_unavailable", instance_id,
                          enabled_roles, host, entry, remaining(deadline))
        for role, item in topology.items():
            item["held"] = role in held
            item["maintenance"] = next(value.get("maintenance", "serve" if role == http else "stop")
                                       for value in entry["topology"]["roles"] if value["name"] == role.role)
            if enabled is not None:
                item["enabled"] = role in enabled
    ready = None if recorded_status == "never_deployed" and not state.get("current") else checked(problems, "readiness_check_unavailable", instance_id, readiness, entry["allocations"]["http_port"], deadline)
    live_maintenance = None
    migrations = None
    if os.geteuid() == 0:
        from release import current_release_link, migration_report
        current_path = current_release_link(host, entry)
        if current_path.is_symlink():
            migrations = checked(problems, "migration_status_unavailable", instance_id,
                                 migration_report, host, entry, current_path, None,
                                 remaining(deadline, MIGRATION_REPORT_TIMEOUT),
                                 detail=_migration_problem_detail)
            live_maintenance = checked(problems, "maintenance_probe_unavailable", instance_id,
                                       maintenance.status, host, entry, current_path,
                                       remaining(deadline, MIGRATION_REPORT_TIMEOUT))
    elif ready is not None and not ready["ready"]:
        problem(problems, "maintenance_probe_unavailable", instance_id,
                detail="Run the report as root to distinguish maintenance from an outage.")
    if ready is not None and live_maintenance and live_maintenance["down"]:
        ready = maintenance.classify_readiness(ready, live_maintenance)
        for role, item in topology.items():
            if item.get("maintenance") == "stop" and item["state"] and item["state"]["active"] == "active":
                problem(problems, "maintenance_still_admitting", instance_id,
                        detail=f"{role.role} still runs while the shared record is down; use deploy down for immediate fencing.")
    cert = None
    if not rehearsal:
        cert = checked(problems, "certificate_check_unavailable", instance_id, certificate, profile.get("domain"), deadline)
        certificate_problems(problems, instance_id, cert)
        deferred = entry.get("certificate", {}).get("renewal_deferred")
        if deferred:
            problem(problems, "certificate_renewal_unverified", instance_id, detail=string(deferred.get("detail"), 1024))
            if cert is not None:
                cert["renewal_deferred"] = {"checked_at": string(deferred.get("checked_at")),
                                            "detail": string(deferred.get("detail"), 1024)}
        effective = checked(problems, "certificate_effective_renewal_unverified", instance_id,
                            _effective_renewal, host, entry, profile)
        if effective is not None:
            if cert is not None:
                cert["effective_renewal"] = effective
            if effective["state"] != "verified":
                problem(problems, "certificate_effective_renewal_unverified", instance_id)
    pending = entry.get("deployment_selection", {}).get("admission", {}).get("disposition") == "pending"
    if recorded_status in {"stopped", "degraded"} and not pending:  # Pending admission starts nothing on reboot.
        enabled = checked(problems, "service_enablement_unavailable", instance_id,
                          enabled_roles, host, entry, remaining(deadline))
        if enabled is not None:
            for role, item in topology.items():
                item["enabled"] = role in enabled
                if role in enabled and role not in held and item["state"] and item["state"]["active"] == "inactive":
                    action = f"ACTION=stop ROLE={role.role}" if recorded_status == "degraded" else "ACTION=stop"
                    problem(problems, "stopped_role_enabled", instance_id,
                            detail=f"{role.role} ({item['unit']}) is inactive but enabled and will start on reboot. Run {action} again to keep it stopped.")
    if recorded_status == "degraded":
        problem(problems, "instance_degraded", instance_id)
    if not rehearsal and recorded_status != "stopped":
        if https_closed and ("deployment_selection" in entry or state.get("current")):
            problem(problems, firewall.HTTPS_CLOSED, instance_id, detail=https_closed)
        if state.get("current"):
            for role, item in topology.items():
                if role not in held and item["state"] and item["state"]["active"] == "inactive":
                    problem(problems, "role_inactive", instance_id)
    current, previous = release(state.get("current")), release(state.get("previous"))
    consistent = True
    if recorded_status in {"healthy", "rolled_back"} and (not current or not ready or (not ready["ready"] and ready.get("status") != "maintenance") or not unit_status or unit_status["active"] != "active"):
        consistent = False
    if recorded_status in {"healthy", "rolled_back"} and any(not item["state"] or item["state"]["active"] != "active" for role, item in topology.items() if role not in held):
        consistent = False
    if recorded_status == "never_deployed" and (current or (unit_status and unit_status["active"] not in {"inactive", "failed"})):
        consistent = False
    if recorded_status in {"never_deployed", "stopped"} and any(item["state"] and item["state"]["active"] not in {"inactive", "failed"} for item in topology.values()):
        consistent = False
    if provisioning.get("state") == "ready" and unit_status and unit_status.get("load") != "loaded":
        consistent = False
    if provisioning.get("state") == "ready" and any(not item["state"] or item["state"].get("load") != "loaded" for item in topology.values()):
        consistent = False
    if state.get("configuration_revision") != entry.get("configuration_revision"):
        consistent = False
    current_path = host.paths.opt(name) / "current"
    expected_executable = None
    try:
        if current:
            expected = host.paths.opt(name) / "releases" / (current["version"] or "")
            # A matching dangling link or a release-directory symlink is stale
            # metadata, even if an already running process still serves traffic.
            check_path(expected, "directory")
            expected_executable = str(expected / "artisan")
            consistent = consistent and expected.is_dir() and current_path.is_symlink() and current_path.resolve(strict=True) == expected
        elif current_path.exists() or current_path.is_symlink():
            consistent = False
    except ReportBudgetExceeded:
        raise
    except (DeployError, OSError, RuntimeError):
        consistent = False
    expected_executables = {role: expected_executable for role in topology}
    if "deployment_selection" in entry:
        expected_executables = ({role: str(host.paths.p(spec.executable)) for role, spec in selected[2].specs.items()}
                                if selected else {})
    for role, item in topology.items():
        observed = item["state"]
        if not observed or observed["active"] != "active":
            continue
        expected_executable = expected_executables.get(role)
        if not expected_executable or not integer(observed.get("main_pid")):
            code = "running_release_mismatch"
        elif observed.get("exe") is None:
            code = "running_release_unverified"
        elif observed["exe"] != expected_executable:
            code = "running_release_mismatch"
        else:
            continue
        consistent = False
        problem(problems, code, instance_id)
    if not consistent:
        problem(problems, "instance_state_inconsistent", instance_id)
    namespace = entry["allocations"].get("namespace", {})
    paths = instance_paths(name)
    registered_backup, recorded_backup = entry.get("backup"), state.get("backup")
    backup = backup_freshness({"configuration_revision": entry.get("configuration_revision"), "backup": {
        **(registered_backup if isinstance(registered_backup, dict) else {}),
        **(recorded_backup if isinstance(recorded_backup, dict) else {}),
    }}, problems, instance_id)
    result = {
        "instance_id": instance_id, "name": name, "environment": string(entry.get("environment")),
        "runtime_environment": string(profile.get("runtime_environment")), "domain": string(profile.get("domain")),
        "architecture": string(profile.get("architecture")), "port": integer(entry["allocations"]["http_port"]),
        "database": string(entry["allocations"].get("database")), "redis_user": string(entry["allocations"].get("redis_user")),
        "namespace": {key: string(namespace.get(key)) for key in ("application", "environment")},
        "unit": expected_unit, "paths": {key: paths[key] for key in ("application", "data")},
        "provisioning": {"state": string(provisioning.get("state")), "steps": [item for item in provisioning.get("completed_steps", []) if string(item, 64)] if isinstance(provisioning.get("completed_steps"), list) else []},
        "configuration_revision": integer(entry.get("configuration_revision")),
        "status": "unknown" if recorded_status in {"healthy", "rolled_back"} and not consistent else recorded_status,
        "recorded_status": recorded_status, "metadata_consistent": consistent,
        "current_release": current, "previous_release": previous, "migrations": migrations, "last_attempt": attempt(state.get("last_attempt")),
        "service": unit_status, "services": services_document(topology), "readiness": ready, "maintenance": live_maintenance, "certificate": cert, "backup": backup,
        "created_at": string(entry.get("created_at")), "updated_at": string(entry.get("updated_at")),
    }
    if profile.get("schema") == 3:
        import shared_directories
        from topology import parse_topology
        result["shared_directories"] = checked(problems, "shared_directory_unavailable", instance_id,
            shared_directories.report, host, parse_topology(entry["topology"], registered=True), instance_id,
            entry["allocations"]["uid"], entry["allocations"]["gid"])
        for directory in result["shared_directories"] or ():
            if directory.get("finding"):
                problem(problems, directory["finding"], instance_id)
        from feature_lifecycle import network_report
        result["network"] = checked(problems, "declared_network_unavailable", instance_id,
                                    network_report, host, entry, host_claims, host_confinement, host_external)
        if result["network"]:
            for finding in result["network"]["findings"]:
                problem(problems, finding["code"], instance_id)
            for finding in result["network"]["unexpected_exposure"]:
                listener_problem(problems, finding)
    if os.geteuid() == 0 and selected:
        # Admission directories are root-private, so only a root report can count them.
        from admission import use, use_high
        try:
            result["admission_use"] = use(host, instance_id, selected[2])
        except ReportBudgetExceeded:
            raise
        except Exception:
            # Optional observation: whatever fails here must not break the report.
            result["admission_use"] = None
        for detail in use_high(result["admission_use"]) if result["admission_use"] else ():
            problem(problems, "admission_use_high", instance_id, detail=detail)
    if os.geteuid() == 0 and provisioning.get("state") == "ready":
        from backup import shared_access
        for code, detail in checked(problems, "backup_access_unavailable", instance_id,
                                    lambda: shared_access(host, host.read_registry(), entry)) or ():
            problem(problems, code, instance_id, detail=detail)
    copy_report_details(host, entry, topology, selected, result.get("network"), problems, deadline)
    result["services"] = services_document(topology)
    # Without a deployment selection there is no required set of copies.
    if not rehearsal and result["status"] != "stopped" and "deployment_selection" in entry and any(
            "readiness" in item and not item.get("held") and
            (not item.get("enabled") or not (item.get("readiness") or {}).get("ready")) for item in topology.values()):
        result["status"] = "degraded"
        problem(problems, "instance_degraded", instance_id)
    if os.geteuid() == 0 and is_feature(entry) and result.get("admission_use", {}) is not None:
        payload_rows.append((entry, state, result))
    return result


def claim_inventory(registry):
    """Validate the whole host's declarations before using any as exposure claims."""
    import listeners
    from contracts import require
    from topology import parse_profile, parse_topology
    require(isinstance(registry, dict) and isinstance(registry.get("instances"), dict),
            "invalid_registry", "Host listener inventory requires a complete registry.")
    claims = []
    for instance_id, entry in registry["instances"].items():
        if entry["profile"].get("schema") != 3:
            continue
        profile = parse_profile(entry["profile"], parse_topology(entry["topology"], registered=True))
        require(profile.instance_id == instance_id, "invalid_registry", "Listener claims belong to another instance.")
        selected = listeners.public_claims(profile)
        listeners.require_available(selected, claims, ())
        claims.extend(selected)
    return tuple(claims)


def confined_network(host, registry):
    """Only fresh filter and cgroup ownership proof can hide a wildcard exposure."""
    from release import service
    import listeners
    import network_confinement
    from topology import parse_topology
    rows, private = [], []
    observed = None
    for instance_id, entry in registry["instances"].items():
        topology = parse_topology(entry["topology"], registered=True)
        names = [role.common.name for role in topology.roles if role.common.confinement == "loopback"]
        if not names:
            continue
        inventory = None
        for name in names:
            row = {"instance_id": instance_id, "role": name, "confinement": "loopback", "state": "unverified"}
            rows.append(row)
            try:
                if "deployment_selection" not in entry:
                    row["state"] = "not_started"
                    continue
                if inventory is None:
                    inventory = listeners._feature_inventory(host, entry, entry["deployment_selection"]["selected_resolution_id"])
                copies = inventory.copies(name)
                if not copies:
                    row["state"] = "not_placed"
                    continue
                for index, identity in enumerate(copies):
                    if index:
                        row = {"instance_id": instance_id, "role": name, "confinement": "loopback", "state": "unverified"}
                        rows.append(row)
                    if len(copies) > 1:
                        row["ordinal"] = identity.ordinal
                    if service(host, inventory.units[identity])["ActiveState"] != "active":
                        row["state"] = "inactive"
                        continue
                    proof = network_confinement.isolation(host, inventory, identity)
                    owners = listeners.process_members(host, inventory.units[identity])
                    if observed is None:
                        observed = listeners.observe_sockets(host)
                    claims = [claim for claim in listeners.private_claims(instance_id, inventory.resolution, inventory.topology)
                              if claim.identity == identity]
                    private.extend(socket for socket in observed if socket.pids and set(socket.pids) <= owners
                                   and any(listeners.matches(claim, socket.socket) for claim in claims))
                    row.update(state="verified", proof=proof)
            except ReportBudgetExceeded:
                raise
            except (DeployError, OSError, ValueError, KeyError):
                pass
    return {"roles": rows, "sockets": tuple(private)}


def declared_network(host, profile, *, topology, entry=None, resolution=None, closure=None, dns_observations=(), host_claims=None, host_confinement=None, host_external=None):
    """The caller may supply its selected resolution/closure; never read private envs.

    Without that selection a declared port is not silently accepted as owned.
    Historical closure records are labelled recorded, not a fresh start permit.
    """
    import certificates
    import edge
    import firewall
    import listeners
    policies = listeners.public_policies(profile, topology)
    claims = listeners.public_claims(profile)
    observed = listeners.observe_sockets(host)
    findings = [finding for finding in edge.listener_findings(profile, topology=topology) if finding["kind"] == "warning"]
    owners = {}
    if host_claims is None:
        try:
            host_claims = claim_inventory(host.read_registry())
        except (DeployError, OSError, ValueError, KeyError, TypeError):
            host_claims = ()
            findings.append({"code": "host_listener_inventory_unverified"})
    inventory = tuple(dict.fromkeys((*host_claims, *claims)))
    unexpected = []
    try:
        owners["nginx"] = listeners.process_members(host, "nginx.service")
    except (DeployError, OSError, ValueError):
        findings.append({"code": "listener_owner_unverified"})
    edge_verified = False
    if resolution is not None and entry is not None:
        try:
            lineage = entry["certificate"]["lineage"] if any(policy.tls == "edge" for policy in policies.values()) else None
            expected = edge.stream_projection(profile, resolution, lineage, topology=topology)
            directory = host.paths.p(edge.RUNTIME + "/" + profile.instance_id)
            selected = {name: content for name, content in expected.items() if (directory / name).exists()}
            if (directory / "http-open.conf").exists():
                selected["http-open.conf"] = '"" 1;\n'
            edge.observe_projection(host, profile.instance_id, resolution.roles, expected=selected)
            edge_verified = True
        except (DeployError, OSError, ValueError):
            findings.append({"code": "nginx_projection_unverified"})
    else:
        findings.append({"code": "nginx_projection_unverified"})
    confinement = host_confinement
    if confinement is None:
        confinement = confined_network(host, host.read_registry()) if any(
            role.common.confinement for role in topology.roles) else {"roles": [], "sockets": ()}
    confined = set(confinement["sockets"])
    own_confinement = [row for row in confinement["roles"] if row["instance_id"] == profile.instance_id]
    findings.extend({"code": "network_confinement_unverified", "role": row["role"]}
                    for row in own_confinement if row["state"] == "unverified")
    for finding in listeners.ownership_findings(inventory, tuple(s for s in observed if s not in confined), owners,
                                               edge_verified=edge_verified, host=host, external=host_external):
        # Unclaimed exposure belongs to the host scanner. Other instances' socket
        # ownership is assessed with their own selected projection, not this one.
        if finding.get("instance_id") == profile.instance_id:
            findings.append(finding)
        elif finding["code"] == "unexpected_public_listener" and not (finding["transport"] == "tcp" and finding["port"] in PUBLIC_PORTS):
            unexpected.append(finding)
    policy = "unverified"
    if claims:
        try:
            firewall.observe(host, profile.instance_id, claims)
            policy = "closed"
        except (DeployError, OSError, ValueError):
            try:
                firewall.observe(host, profile.instance_id, claims, bindings=profile.listeners, opened=True)
                policy = "runtime_exposure"
            except (DeployError, OSError, ValueError):
                findings.append({"code": "firewall_policy_unverified"})
    answers = {o.hostname: o for o in dns_observations}
    for _, binding in profile.listeners:
        if binding.dns_mode == "managed":
            continue
        if binding.hostname not in answers:
            try:
                answers[binding.hostname] = listeners.observe_dns(binding)
            except ReportBudgetExceeded:
                raise
            except (DeployError, OSError, ValueError):
                findings.append({"code": "external_dns_observation_unavailable", "hostname": binding.hostname})
    dns = [listeners.external_dns(binding, answers.get(binding.hostname)) for _, binding in profile.listeners
           if binding.dns_mode == "external"]
    for value in dns:
        findings.append({"code": "external_dns_proxy_mode_unverified", "hostname": value["hostname"]})
        if value["state"] != "resolved":
            finding = {"code": "external_dns_observation_" + value["state"], "hostname": value["hostname"]}
            if finding not in findings:
                findings.append(finding)
        if value["addresses_match"] is False:
            findings.append({"code": "external_dns_drift", "hostname": value["hostname"]})
    if entry:
        import dns as managed_dns
        managed = managed_dns.report(host, entry, profile)
        dns.extend(managed)
        findings.extend({"code": "managed_dns_" + value["state"], **({"hostname": value["hostname"]} if "hostname" in value else {})}
                        for value in managed if value["state"] != "verified")
    for name, binding in profile.listeners:
        if any(ipaddress.ip_network(cidr).prefixlen == 0 for cidr in binding.source_cidrs):
            findings.append({"code": "listener_broad_sources", "listener": name})
        findings.append({"code": "listener_origin_disclosed", "listener": name})
    tls = None
    if entry is not None and any(policy.tls == "edge" for policy in policies.values()):
        tls = certificates.inspect(host, entry)
        if tls["state"] != "ready":
            findings.append({"code": "listener_tls_unverified"})
            if tls.get("effective_renewal", {}).get("state") != "verified" and "effective_renewal" in tls:
                findings.append({"code": "certificate_effective_renewal_unverified"})
        elif resolution is not None:
            try:
                tls = {**tls, "effective": certificates.verify_network_consumers(host, entry)}
            except (DeployError, OSError, ValueError):
                findings.append({"code": "certificate_effective_renewal_unverified"})
    admission = {"recorded_stage": None, "scope": [], "observed_at": None, "current_proof": False}
    if closure is not None:
        from contracts import record_document
        record_document(closure)
        if {u.instance_id for u in closure.units} != {profile.instance_id}:
            raise ValueError("closure scope mismatch")
        admission.update(recorded_stage=closure.stage.value, observed_at=closure.observed_at,
                         scope=[{"role": u.role, "ordinal": u.ordinal} for u in closure.units])
        if closure.stage.value == "ingress_withdrawn":
            findings.append({"code": "application_admission_unverified"})
    return {"listeners": [{"role": c.role, "listener": c.listener, "ordinal": c.ordinal,
                            "transport": c.socket.transport, "family": c.socket.family, "address": c.socket.address,
                            "port": c.socket.port, "expected_owner": c.owner,
                            "tls": policies[c.role + "." + c.listener].tls,
                            "proxy_protocol": policies[c.role + "." + c.listener].proxy_protocol,
                            "authentication": policies[c.role + "." + c.listener].authentication} for c in claims],
            "confinement": own_confinement,
            "private_listeners": [{"role": c.role, "listener": c.listener, "address": c.socket.address,
                                   **({"ordinal": c.ordinal} if dict(profile.placement).get(c.role, 1) > 1 else {}),
                                   "port": c.socket.port, "transport": "tcp", "visibility": "private",
                                   "wildcard": c.wildcard, "confinement": next(
                                       r.common.confinement for r in topology.roles if r.common.name == c.role)}
                                  for c in listeners.private_claims(profile.instance_id, resolution, topology)] if resolution else [],
            "firewall": policy, "dns": dns, "tls": tls, "admission": admission, "findings": findings,
            "unexpected_exposure": unexpected}


def publish_boot_admission(host, entry, row, problems, deadline=None):
    """Status owns a short local budget. Report owns its outer inventory alarm."""
    row["boot_admission"] = {"state": "unknown"}
    try:
        if deadline is None:
            with wall_clock_budget(CHECK_TIMEOUT):
                from boot_admission import observe
                observed, codes = observe(host, entry, time.monotonic() + CHECK_TIMEOUT)
        else:
            from boot_admission import observe
            observed, codes = observe(host, entry, deadline)
    except ReportBudgetExceeded:
        if deadline is not None:
            raise
        return
    except Exception:
        return
    row["boot_admission"] = observed
    for code in codes:
        problem(problems, code, entry["profile"]["instance_id"])


@dataclass
class PayloadStock:
    observed: int = 0
    metadata_eligible: int = 0
    unknown: int = 0
    oversized_count: int = 0
    oversized_declared_bytes: int = 0
    size_incomplete: bool = False
    inventory_incomplete: bool = False
    detached: int = 0

    def block(self, *, releases=False):
        return dict(asdict(self), used=self.observed, reclaimable=None if releases else 0, bound=None)


def enrich_payload_rows(host, rows, deadline):
    try:
        pending = []
        incomplete = {"observed": 0, "used": 0, "metadata_eligible": 0, "unknown": 0,
                      "oversized_count": 0, "oversized_declared_bytes": 0, "reclaimable": 0,
                      "detached": 0, "bound": None, "inventory_incomplete": True, "size_incomplete": True}
        for entry, state, row in rows:
            try:
                retention = entry["profile"].get("retention", {})
                row["admission_use"] = {**row.get("admission_use", {}),
                                        "server_releases": retention.get("server_releases") if isinstance(retention, dict) else None,
                                        "releases": {**incomplete, "reclaimable": None}, "artifact_trees": incomplete.copy()}
            except Exception:
                continue  # A single assignment leaves the baseline intact if building the default fails.
            pending.append((entry, state, row))

        seconds = deadline - time.monotonic()
        if not pending or seconds <= 0:
            return
        with wall_clock_budget(seconds):
            from payload_inventory import observe
            for entry, state, row in pending:
                if time.monotonic() >= deadline:
                    return
                releases, trees = PayloadStock(), PayloadStock()
                observe(host, entry, state, releases, trees, deadline=deadline)
                measured = {**row["admission_use"], "releases": releases.block(releases=True), "artifact_trees": trees.block()}
                if time.monotonic() >= deadline:
                    return
                row["admission_use"] = measured
    except Exception:
        pass  # A failed observation or formatter leaves this and later rows at their defaults.


def collect_report(host):
    """Collect on the main Unix thread, retaining partial results at the deadline."""
    deadline = time.monotonic() + REPORT_BUDGET
    problems = []
    result = {"schema": REPORT_SCHEMA, "generated_at": now(), "complete": True,
              "host": {"host_id": None, "hostname": None, "layout_version": None,
                       "registry_updated_at": None, "failed_units": None, "network": None, "ssh": None, "database_connections": None,
                       "resources": dict.fromkeys(("cpu_count", "load_average", "memory_total_bytes", "memory_available_bytes", "disk_total_bytes", "disk_available_bytes", "uptime_seconds"))},
              "shared_services": dict.fromkeys(("postgresql", "redis", "nginx")), "projects": [], "problems": problems}
    payload_rows = []
    try:
        with wall_clock_budget(REPORT_BUDGET):
            collect_inventory(host, result, deadline, payload_rows)
    except ReportBudgetExceeded:
        problem(problems, "report_budget_exhausted")
    if time.monotonic() >= deadline:
        # A dependency can translate the alarm exception into its own I/O error.
        problem(problems, "report_budget_exhausted")
    result["projects"].sort(key=lambda p: (p["project"] or "", p["project_id"]))
    for project in result["projects"]:
        project["instances"].sort(key=lambda i: (i["environment"] or "", i["instance_id"]))
    result["complete"] = not problems
    enrich_payload_rows(host, payload_rows, deadline)
    return result


def collect_inventory(host, result, deadline, payload_rows):
    problems = result["problems"]
    result["host"]["hostname"] = string(checked(problems, "hostname_unavailable", None, socket.gethostname))
    resources(host, problems, result["host"]["resources"])
    result["host"]["failed_units"] = failed_units(host, problems, deadline)
    result["host"]["ssh"] = ssh(host, problems, deadline)
    try:
        registry = host.read_registry(missing=False)
        if not isinstance(registry, dict) or registry.get("schema") != 2 or registry.get("layout_version") != 2 or not identifier(registry.get("host_id")) or not isinstance(registry.get("instances"), dict):
            raise ValueError("invalid registry")
    except ReportBudgetExceeded:
        raise
    except Exception:
        problem(problems, "registry_unavailable")
        result["host"]["network"] = {"external_listeners": None}
        network(host, problems, deadline, observed_network=result["host"]["network"])
        return
    claims = checked(problems, "host_listener_inventory_unverified", None, claim_inventory, registry) or ()
    confinement = checked(problems, "network_confinement_unverified", None, confined_network, host, registry) or {"roles": [], "sockets": ()}
    if any(row["state"] == "unverified" for row in confinement["roles"]):
        problem(problems, "network_confinement_unverified")
    result["host"]["network"] = {"external_listeners": None}
    external = external_network(host, registry, problems)
    if external:
        result["host"]["network"]["external_listeners"] = external.rows
    network(host, problems, deadline, claims=claims, confined=confinement["sockets"], external=external,
            observed_network=result["host"]["network"])
    result["host"].update({"host_id": registry["host_id"], "layout_version": registry["layout_version"], "registry_updated_at": string(registry.get("updated_at"))})
    closed = firewall.closed_http_detail(result["host"]["network"]["http_ports"])
    observe_shared_services(host, registry, deadline, problems, observed=result["shared_services"])
    result["host"]["database_connections"] = checked(problems, "database_connections_unavailable", None,
                                                     capacity.connections, registry)
    projects = {}
    selected = []
    entries = list(registry["instances"].values())
    if len(entries) > MAX_INSTANCES:
        problem(problems, "instance_limit_exceeded")
    for entry in entries[:MAX_INSTANCES]:
        if not isinstance(entry, dict) or not identifier(entry.get("project_id")) or entry.get("host_id") != registry["host_id"]:
            problem(problems, "instance_identity_invalid")
            continue
        item = instance_report(host, entry, deadline, problems, payload_rows=payload_rows,
                               host_claims=claims, host_confinement=confinement, host_external=external, https_closed=closed)
        if item is None:
            continue
        project = projects.get(entry["project_id"])
        if project is None:
            project = {"project_id": entry["project_id"], "project": string(entry["allocations"]["namespace"]["application"]), "instances": []}
            projects[entry["project_id"]] = project
            result["projects"].append(project)
        project["instances"].append(item)
        if os.geteuid() == 0 and "deployment_selection" in entry:
            selected.append((entry, item))
    for entry, item in selected:
        remaining(deadline)
        publish_boot_admission(host, entry, item, problems, deadline)
