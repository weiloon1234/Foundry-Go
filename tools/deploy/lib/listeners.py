"""Socket ownership, reservations and network evidence for the admission owner.

The caller holds host then instance locks and retains *all* historical resolutions
while processes, pending operations or nginx workers can still reference them.
This module does not select deployments, grant permits or write admission state.
"""
from dataclasses import asdict, dataclass, replace
import ipaddress
from pathlib import Path
import re
import stat
import subprocess
import time
import uuid

from services import role_names
from contracts import unit_selection_identities, unit_selection_names

from contracts import (AllocatedEndpoint, UnixEndpoint, UnitIdentity, ClosureEvidence, ClosureStage, DNSObservation, DeployError,
                       canonical_digest, contract_uuid, now, record_document, require)


@dataclass(frozen=True)
class SocketIdentity:
    transport: str
    family: int
    address: str
    port: int

    def __post_init__(self):
        address = ipaddress.ip_address(self.address)
        require(self.transport in ("tcp", "udp") and self.family == address.version
                and type(self.port) is int and 0 < self.port < 65536,
                "listener_invalid", "Invalid socket identity.")


@dataclass(frozen=True)
class ListenerClaim:
    instance_id: str
    role: str
    listener: str
    ordinal: int
    socket: SocketIdentity
    owner: str
    wildcard: bool = False

    @property
    def identity(self):
        return UnitIdentity(self.instance_id, self.role, self.ordinal)


@dataclass(frozen=True)
class ObservedSocket:
    socket: SocketIdentity
    pids: tuple[int, ...]
    inode: int | None = None


def conflicts(left, right):
    """IPv6 wildcards may also bind IPv4, irrespective of host sysctl defaults."""
    if left.transport != right.transport or left.port != right.port:
        return False
    a, b = ipaddress.ip_address(left.address), ipaddress.ip_address(right.address)
    if a == ipaddress.ip_address("::") or b == ipaddress.ip_address("::"):
        return True
    if getattr(a, "ipv4_mapped", None):
        a = a.ipv4_mapped
    if getattr(b, "ipv4_mapped", None):
        b = b.ipv4_mapped
    return a.version == b.version and (a == b or a.is_unspecified or b.is_unspecified)


def public_policies(profile, topology):
    """Resolve modes from the matching topology, never from an address binding."""
    from topology import expand_placement, public_listener_policies
    expand_placement(topology, profile.instance_id, profile.placement)
    return public_listener_policies(topology, profile.placement, profile.listeners)


def public_claims(profile):
    return tuple(ListenerClaim(profile.instance_id, *name.split("."), ordinal,
                               SocketIdentity("tcp", ipaddress.ip_address(address).version, address, port), "nginx")
                 for name, binding in profile.listeners for ordinal, port in enumerate(binding.ports, 1) for address in binding.public_addresses)


def wildcard_listeners(topology):
    from topology import ExecutableRole
    return frozenset((role.common.name, name) for role in topology.roles if isinstance(role, ExecutableRole)
                     for name, listener in role.listeners if listener.wildcard)


def reservation_socket(claim):
    if isinstance(claim, ListenerClaim) and claim.wildcard:
        return SocketIdentity("tcp", 6, "::", claim.socket.port)
    return claim.socket


def matches(claim, socket):
    return claim.socket == socket or (claim.wildcard and socket.transport == "tcp"
        and socket.port == claim.socket.port and ipaddress.ip_address(socket.address).is_unspecified)


def private_claims(instance_id, resolution, topology):
    wildcards = wildcard_listeners(topology)
    return tuple(ListenerClaim(instance_id, endpoint.role, endpoint.listener, endpoint.ordinal,
                               SocketIdentity("tcp", ipaddress.ip_address(endpoint.address).version,
                                              endpoint.address, endpoint.port), "application",
                               (endpoint.role, endpoint.listener) in wildcards)
                 for endpoint in resolution.endpoints)


def require_available(requested, reserved, observed):
    """New allocations cannot reuse even an identical historical claim."""
    requested, reserved, observed = tuple(requested), tuple(reserved), tuple(observed)
    for index, claim in enumerate(requested):
        require(not any(conflicts(reservation_socket(claim), reservation_socket(other)) for other in (*reserved, *requested[:index], *observed)),
                "listener_conflict", "A requested socket overlaps a reservation or a live socket.")


FIRST_PRIVATE_PORT, LAST_PRIVATE_PORT = 18000, 60999


def allocate_private(instance_id, roles, reserved, observed, *, first=FIRST_PRIVATE_PORT, last=LAST_PRIVATE_PORT, wildcards=()):
    """Resolve (UnitIdentity, listener) pairs once; retain every prior reservation."""
    contract_uuid(instance_id)
    result, claims = [], list(reserved)
    from contracts import REDIS_PORT
    for identity, name in roles:
        require(isinstance(identity, UnitIdentity) and identity.instance_id == instance_id,
                "network_scope", "Listener allocation requires a unit of the selected instance.")
        role = identity.role
        for port in range(first, last + 1):
            if port == REDIS_PORT:
                continue
            endpoint = AllocatedEndpoint.parse({"role": role, "listener": name, "address": "127.0.0.1", "port": port,
                                                "ordinal": identity.ordinal})
            claim = ListenerClaim(instance_id, role, name, identity.ordinal, SocketIdentity("tcp", 4, endpoint.address, port), "application",
                                  (role, name) in wildcards)
            if any(conflicts(reservation_socket(claim), reservation_socket(other)) for other in (*claims, *observed)):
                continue
            result.append(endpoint)
            claims.append(claim)
            break
        else:
            require(False, "listener_capacity", "No fresh private backend allocation is available.")
    return tuple(result)


def private_listeners(topology, profile):
    from topology import ExecutableRole, expand_placement
    result = []
    for identity, role in expand_placement(topology, profile.instance_id, profile.placement).items():
        if identity.role == "http":
            result.append((identity, "http"))
        elif isinstance(role, ExecutableRole):
            result.extend((identity, name) for name, listener in role.listeners if listener.transport == "tcp")
    return tuple(result)


def unix_endpoints(topology, profile):
    from topology import ExecutableRole, expand_placement
    return tuple(UnixEndpoint.for_listener(profile.instance_id, identity.role, name, listener.socket, ordinal=identity.ordinal)
                 for identity, role in expand_placement(topology, profile.instance_id, profile.placement).items()
                 if isinstance(role, ExecutableRole) for name, listener in role.listeners if listener.transport == "unix")


def parse_sockets(text, transport, family):
    require(len(text) <= 4 * 1024 * 1024, "listener_observation", "Socket inventory exceeds its bound.")
    result = []
    for line in text.splitlines():
        columns = line.split()
        require(len(columns) >= 5, "listener_observation", "Socket inventory is incomplete.")
        address, separator, port = columns[3].rpartition(":")
        address = address.split("%", 1)[0].strip("[]")
        if address == "*":
            address = "0.0.0.0" if family == 4 else "::"
        address = str(ipaddress.ip_address(address))
        require(separator and port.isdigit(), "listener_observation", "Socket inventory is not numeric.")
        inodes = re.findall(r"(?:^|\s)ino:(\d+)(?=\s|$)", line)
        inode = int(inodes[0]) if len(inodes) == 1 and int(inodes[0]) > 0 else None
        result.append(ObservedSocket(SocketIdentity(transport, family, address, int(port)),
                                     tuple(sorted({int(p) for p in re.findall(r"pid=(\d+)", line)})), inode))
    return tuple(result)


def observe_sockets(host):
    result = []
    for family in (4, 6):
        for protocol, flag in (("tcp", "-t"), ("udp", "-u")):
            response = host.run(["ss", "-H", "-l", "-n", "-p", "-e", flag, "-" + str(family)], timeout=5)
            result.extend(parse_sockets(response.stdout, protocol, family))
    return tuple(result)


def process_members(host, unit):
    """Read the entire cgroup-v2 subtree, not only systemd MainPID."""
    result = host.run(["systemctl", "show", unit, "--property=ControlGroup", "--value"], timeout=5)
    group = result.stdout.strip()
    require(group.startswith("/") and ".." not in group.split("/") and group != "/",
            "listener_owner_unverified", "A concrete service cgroup is required.")
    root = host.paths.p("/sys/fs/cgroup" + group)
    require(root.is_dir() and not root.is_symlink(), "listener_owner_unverified", "Service cgroup is unavailable.")
    members = set()
    files = list(root.rglob("cgroup.procs"))
    require(len(files) <= 4096, "listener_owner_unverified", "Service cgroup exceeds its observation bound.")
    for path in files:
        require(not path.is_symlink(), "listener_owner_unverified", "Service cgroup is not inspectable.")
        members.update(int(pid) for pid in path.read_text().split())
    return frozenset(members)


# Executable identity, not a process's mutable comm/argv, identifies OS clients.
NETWORK_CLIENTS = {
    "/usr/lib/systemd/systemd-networkd": ("/system.slice/systemd-networkd.service",),
    "/usr/sbin/NetworkManager": ("/system.slice/NetworkManager.service",),
    "/usr/sbin/dhclient": ("/system.slice/NetworkManager.service", "/system.slice/networking.service"),
}
# It waits for the answer of a time server on a port that the kernel selected, without a connection.
CLOCK_CLIENTS = {"/usr/lib/systemd/systemd-timesyncd": ("/system.slice/systemd-timesyncd.service",)}


def _clients(identity):
    """The programs of the system that hold such a socket to ask, and never to serve."""
    if identity.transport != "udp":
        return {}
    if (identity.family, identity.port) in ((4, 68), (6, 546)):
        return NETWORK_CLIENTS
    return CLOCK_CLIENTS if identity.port >= 1024 else {}


def _network_client(host, observed, processes):
    from admission import protected_path
    clients = _clients(observed.socket)
    if not clients or observed.inode is None or not processes or any(process is None for process in processes.values()):
        return False
    for pid, process in processes.items():
        verified = False
        for executable, groups in clients.items():
            path = host.paths.p(executable)
            try:
                resolved = path.resolve(strict=True)
                protected_path(host, resolved, "file")
                info = resolved.stat()
                if (process["exe"] == str(resolved) and stat.S_ISREG(info.st_mode)
                        and info.st_uid == 0 and not info.st_mode & 0o022
                        and (process["device"], process["inode"]) == (info.st_dev, info.st_ino)
                        and any(group == allowed or group.startswith(allowed + "/")
                                for group in process["groups"] for allowed in groups)):
                    verified = True
                    break
            except (DeployError, OSError):
                continue
        if not verified or not _holds_socket(host, pid, process, observed.inode):
            return False
    return True


def _holds_socket(host, pid, process, inode):
    from release import _process
    # Bind ss's socket to the inspected process, not merely to its reusable PID.
    # _process reads start time on both sides of executable/cgroup inspection.
    before = _process(host, str(pid))
    if before is None or before != process:
        return False
    try:
        found = False
        for count, descriptor in enumerate(host.paths.p(f"/proc/{pid}/fd").iterdir()):
            if count >= 4096:
                return False
            if str(descriptor.readlink()) == f"socket:[{inode}]":
                found = True
                break
        return found and _process(host, str(pid)) == before
    except OSError:
        return False


def socket_processes(host, pids):
    from release import _process
    return {pid: _process(host, str(pid)) for pid in pids}


def process_names(processes):
    names = set()
    for process in processes.values():
        name = Path(process["exe"]).name if process else "unknown"
        names.add(name if re.fullmatch(r"[a-zA-Z0-9_.+-]{1,64}", name) else "unknown")
    return sorted(names or {"unknown"})


def ownership_findings(claims, observed, owners, *, edge_verified=False, host=None, external=None):
    """owners maps UnitIdentity and 'nginx' to freshly observed cgroup PIDs.

    external holds the verified declarations of services that Foundry does not manage.
    """
    findings = []
    for observed_socket in observed:
        identity = observed_socket.socket
        matching = [c for c in claims if matches(c, identity)]
        if not matching:
            if not ipaddress.ip_address(identity.address).is_loopback:
                if external is not None and external.accepts(observed_socket):
                    continue
                processes = socket_processes(host, observed_socket.pids) if host is not None else {}
                if host is not None and _network_client(host, observed_socket, processes):
                    continue
                findings.append({"code": "unexpected_public_listener", **asdict(identity),
                                 "processes": process_names(processes)})
            continue
        for claim in matching:
            expected = owners.get("nginx" if claim.owner == "nginx" else claim.identity, frozenset())
            if (not observed_socket.pids or not set(observed_socket.pids) <= expected
                    or claim.owner == "nginx" and not edge_verified):
                findings.append({"code": "listener_owner_unverified", "instance_id": claim.instance_id,
                                 "role": claim.role, "listener": claim.listener, **asdict(identity)})
    for claim in claims:
        if not any(matches(claim, s.socket) for s in observed):
            findings.append({"code": "declared_listener_absent", "instance_id": claim.instance_id,
                             "role": claim.role, "listener": claim.listener, **asdict(claim.socket)})
    return findings


def ingress_evidence(operation_id, boot_id, old, candidate, units, retained_units_sha256, firewall, edge, *, claims):
    """Only new ingress is withdrawn here; this never authorizes a candidate start."""
    require(firewall.closed and edge.closed and firewall.boot_id == edge.boot_id == boot_id,
            "ingress_unverified", "Fresh closed firewall and edge observations are required.")
    units = tuple(units)
    roles = set(unit_selection_names(units))
    require(roles and roles == set(edge.roles) and len({u.instance_id for u in units}) == 1
            and {u.instance_id for u in units} == {edge.instance_id, firewall.instance_id},
            "ingress_unverified", "Network observations must cover the exact affected instance and roles.")
    require(set(firewall.sockets) == {c.socket for c in claims}
            and all(c.identity in units and c.instance_id == edge.instance_id for c in claims),
            "ingress_unverified", "The firewall proof must cover the complete affected old/candidate socket union.")
    endpoints = tuple(dict.fromkeys(e for r in (old, candidate) for e in r.endpoints
                                   if UnitIdentity(edge.instance_id, e.role, e.ordinal) in units))
    evidence = ClosureEvidence(str(uuid.uuid4()), operation_id, boot_id, old.id, candidate.id, tuple(units),
                               endpoints, retained_units_sha256,
                               canonical_digest({"firewall": firewall.sha256, "edge": edge.sha256}),
                               None, None, now(), ClosureStage.INGRESS_WITHDRAWN)
    record_document(evidence)
    return evidence


def referenced_endpoints(endpoints, references, wildcards=()):
    """The endpoints that one of these nginx upstreams reaches. A wildcard listener answers on every address."""
    targets = {SocketIdentity("tcp", ipaddress.ip_address(r.address).version, r.address, r.port) for r in references}
    return tuple(e for e in endpoints if any(
        conflicts(SocketIdentity("tcp", 6, "::", e.port) if (e.role, e.listener) in wildcards else
                  SocketIdentity("tcp", ipaddress.ip_address(e.address).version, e.address, e.port), target)
        for target in targets))


def complete_closure(evidence, candidate, *, backend_exit_sha256, reserved, old_references, wildcards=(), starts=True):
    """The caller supplies fresh cgroup/job/control-process exit proof for this scope.

    Reference inventory includes HTTP, all old workers and unaffected upstreams.
    Reservations stay live until their owner proves those references retired.
    This conservative path never reuses a possibly referenced address (A/B/A).
    An operation that starts nothing leaves such an address out of its evidence, which then allows no start on it.
    """
    require(evidence.stage is ClosureStage.INGRESS_WITHDRAWN and evidence.candidate_resolution_id == candidate.id,
            "admission_closed_required", "Complete the current ingress withdrawal before closure.")
    instance_id = evidence.units[0].instance_id
    endpoints = tuple(e for e in candidate.endpoints if UnitIdentity(instance_id, e.role, e.ordinal) in evidence.units)
    require(set(endpoints) <= set(reserved) and set(endpoints) <= set(evidence.endpoints),
            "backend_reservation_required", "Candidate backends must retain their exact reservations.")
    references = {(e.address, e.port) for e in old_references}
    reachable = referenced_endpoints(endpoints, old_references, wildcards)
    require(not (starts and reachable), "old_backend_reference", "An old nginx reference can still reach a candidate backend.")
    result = replace(evidence, endpoints=tuple(e for e in evidence.endpoints if e not in reachable),
                     backend_exit_sha256=backend_exit_sha256,
                     old_reference_isolation_sha256=canonical_digest({"reserved": [asdict(e) for e in endpoints],
                         "references": sorted(references)}), observed_at=now(), stage=ClosureStage.APPLICATION_CLOSED)
    record_document(result)
    return result


def external_dns(binding, observation=None, *, provider_dns_only=None):
    """No resolver answer proves provider proxy mode or global propagation."""
    if observation is not None:
        require(isinstance(observation, DNSObservation) and observation.hostname == binding.hostname,
                "dns_observation_invalid", "DNS observation belongs to another hostname.")
    return {"hostname": binding.hostname, "mode": "external", "provider_write": False,
            "provider_dns_only": provider_dns_only,
            "observed_at": observation.observed_at if observation else None,
            "source": observation.source if observation else None,
            "state": observation.state if observation else "unavailable",
            "addresses": list(observation.addresses) if observation and observation.state == "resolved" else None,
            "addresses_match": set(observation.addresses) == set(binding.public_addresses)
                               if observation and observation.state == "resolved" else None,
            "cutover": "pending_external_dns",
            "instructions": [{"name": binding.hostname, "type": "A" if ipaddress.ip_address(a).version == 4 else "AAAA",
                              "address": a, "proxied": False} for a in binding.public_addresses]}


def observe_dns(binding):
    """Bounded recursive lookup; no provider credentials or provider ownership claim."""
    from host import OperationTimeout, resolve_addresses
    try:
        addresses = sorted({str(ipaddress.ip_address(a)) for a in resolve_addresses(binding.hostname, 2)})
        return DNSObservation.parse({"hostname": binding.hostname, "addresses": addresses,
            "observed_at": now(), "source": "recursive", "state": "resolved" if addresses else "unresolved"})
    except OperationTimeout:
        raise  # Retain an enclosing report/operation deadline.
    except OSError:
        state = "unresolved"
    except (subprocess.SubprocessError, DeployError, ValueError):
        state = "unavailable"
    return DNSObservation(binding.hostname, (), now(), "recursive", state)


def _feature_owners():
    import admission
    import services
    return admission, services


def _feature_inventory(host, entry, resolution_id, *, missing=False):
    from contracts import Deployment, RuntimeResolution
    from topology import parse_profile, parse_topology
    admission, services = _feature_owners()
    path = host.paths.opt(entry["name"]) / "runtime" / contract_uuid(resolution_id) / "launch.json"
    try:
        launch = admission.read_owned(host, path, lambda value: value)
    except (DeployError, FileNotFoundError) as error:
        if missing and (isinstance(error, FileNotFoundError) or error.code == "admission_missing") and not path.exists():
            return None
        raise
    topology = parse_topology(launch["topology"])
    profile = parse_profile(launch["profile"], topology)
    resolution = RuntimeResolution.parse(launch["resolution"])
    require(resolution.id == resolution_id and profile.instance_id == entry["profile"]["instance_id"]
            and profile.projection()["domain"] == entry["profile"]["domain"],
            "network_selection", "Launch identity differs from the registered instance.")
    return services.UnitInventory(entry["name"], topology, profile, Deployment.parse(launch["deployment"]), resolution)


def _feature_history(host, registry=None):
    """All immutable launch records remain reservations, including failed candidates."""
    admission, _ = _feature_owners()
    registry = host.read_registry() if registry is None else registry
    result = []
    for identity, entry in registry["instances"].items():
        require(identity == entry["profile"]["instance_id"], "network_inventory", "Invalid host instance inventory.")
        store = admission.AdmissionStore(host, identity)
        launches = store.runtime_resolutions(entry).launches
        for identifier in launches:
            inventory = _feature_inventory(host, entry, identifier, missing=True)
            if inventory is not None:
                result.append((entry, inventory))
    return registry, tuple(result)


def reserved_wildcard_ports(host, registry):
    return {c.socket.port for _, inventory in _feature_history(host, registry)[1]
            for c in private_claims(inventory.profile.instance_id, inventory.resolution, inventory.topology) if c.wildcard}


def _feature_projection(entry, topology, profile, endpoints):
    """Reuse the HTTP/upload renderer with a builtin HTTP-only template view."""
    from pathlib import Path
    from types import SimpleNamespace
    from provision import _template
    from topology import validate_topology
    import edge
    import recovery_rehearsal
    if recovery_rehearsal.active(entry):
        return recovery_rehearsal.projection(entry, endpoints)
    endpoint = next(e for e in endpoints if (e.role, e.listener) == ("http", "http"))
    require(endpoint.address == "127.0.0.1", "network_projection", "The owned HTTP renderer requires IPv4 loopback.")
    view = {**entry, "profile": profile.projection(), "allocations": {**entry["allocations"], "http_port": endpoint.port},
            "topology": validate_topology({"schema": 1, "roles": [{"name": "http"}]})}
    http = _template(Path(__file__).resolve().parents[1], "nginx-https.conf", view)
    return {"http": edge.gate_http(profile.instance_id, http),
            **edge.stream_projection(profile, SimpleNamespace(endpoints=endpoints), entry["certificate"]["lineage"], topology=topology)}


def _http_renderings(projection):
    opened = projection["http"]
    return opened, re.sub(r"proxy_pass http://127\.0\.0\.1:[0-9]+;", "return 503;", opened)


def feature_site(host, entry):
    from contracts import PREFIX
    admission, _ = _feature_owners()
    return admission.protected_path(host, host.paths.p(f"/etc/nginx/sites-available/{PREFIX}-{entry['name']}.conf"), "file")


def renders_site(entry, inventory, text):
    projection = _feature_projection(entry, inventory.topology, inventory.profile, inventory.resolution.endpoints)
    return text in _http_renderings(projection)


def _feature_http(host, entry, inventory, history, *, closed, write=True):
    """Only exact owned renderings may be replaced. Closed HTTP has no upstream."""
    admission, _ = _feature_owners()
    projection = _feature_projection(entry, inventory.topology, inventory.profile, inventory.resolution.endpoints)
    site = feature_site(host, entry)
    enabled = host.paths.p(f"/etc/nginx/sites-enabled/{site.name}")
    admission.protected_path(host, enabled.parent, "directory")
    require(enabled.is_symlink() and enabled.resolve() == site, "network_projection", "The owned HTTP site must be enabled.")
    opened, withdrawn = _http_renderings(projection)
    # Initial adoption can start from the existing ungated HTTP/upload site.
    from provision import _template
    from pathlib import Path
    from topology import validate_topology
    view = {**entry, "topology": validate_topology({"schema": 1, "roles": [{"name": "http"}]})}
    initial = _template(Path(__file__).resolve().parents[1], "nginx-https.conf", view)
    current = admission.protected_path(host, site, "file").read_text()
    require(current in (opened, withdrawn, initial) or any(
        owner["profile"]["instance_id"] == inventory.profile.instance_id and renders_site(owner, previous, current)
        for owner, previous in history),
            "network_projection", "HTTP configuration is foreign or differs from retained owned projections.")
    target = withdrawn if closed else opened
    if not write:
        require(current == target, "network_not_withdrawn", "The owned HTTP site is not withdrawn.")
    elif current != target:
        host.owned_write(site, target)
    return projection


def _feature_availability(host, entry, topology, profile, operation_id):
    import edge
    contract_uuid(operation_id)
    require(profile.instance_id == entry["profile"]["instance_id"], "network_scope", "Allocation belongs to another instance.")
    public_policies(profile, topology)
    registry, history = _feature_history(host)
    from report import claim_inventory
    observed = observe_sockets(host)
    import recovery_rehearsal
    requested = () if recovery_rehearsal.active(entry) else public_claims(profile)
    other = tuple(c for c in claim_inventory(registry) if c.instance_id != profile.instance_id)
    other += tuple(c for _, inv in history if inv.profile.instance_id != profile.instance_id for c in public_claims(inv.profile))
    owned = {c.socket for _, inv in history if inv.profile.instance_id == profile.instance_id for c in public_claims(inv.profile)}
    nginx = process_members(host, "nginx.service") if owned else frozenset()
    unknown = tuple(s for s in observed if not (s.socket in owned and s.pids and set(s.pids) <= nginx))
    reserved = tuple(c for _, inv in history for c in private_claims(inv.profile.instance_id, inv.resolution, inv.topology))
    reserved += tuple(ListenerClaim(identity, "http", "http", 1,
                      SocketIdentity("tcp", 4, "127.0.0.1", owner["allocations"]["http_port"]), "application")
                      for identity, owner in registry["instances"].items())
    shared_postgres = registry.get("shared", {}).get("postgresql", {})
    if shared_postgres.get("port"):
        reserved += (ListenerClaim(profile.instance_id, "postgresql", "postgresql", 1,
                     SocketIdentity("tcp", 6, "::", shared_postgres["port"]), "postgresql"),)
    from external_listeners import reservations
    reserved += reservations((profile.projection(), *(owner["profile"] for identity, owner in registry["instances"].items()
                                                      if identity != profile.instance_id)))
    require_available(requested, (*other, *reserved), unknown)
    reserved += (*other, *requested, *(c for _, inv in history for c in public_claims(inv.profile)))
    # Reading the effective inventory is deliberately different from retain_global_references (which writes).
    references = (*edge.upstream_references(host), *edge.captured_references(host))
    for _, inv in history:
        references += tuple(SocketIdentity("tcp", ipaddress.ip_address(e.address).version, e.address, e.port)
                            for e in edge.retained_references(host, inv.profile.instance_id))
    return reserved, (*observed, *(ObservedSocket(s, ()) for s in references))


def validate_pending_endpoints(host, entry, topology, profile, operation_id, resolution):
    from contracts import REDIS_PORT
    reserved, observed = _feature_availability(host, entry, topology, profile, operation_id)
    claims = private_claims(profile.instance_id, resolution, topology)
    require(tuple((c.identity, c.listener) for c in claims) == private_listeners(topology, profile)
            and all(e.address == "127.0.0.1" and FIRST_PRIVATE_PORT <= e.port <= LAST_PRIVATE_PORT
                    and e.port != REDIS_PORT for e in resolution.endpoints)
            and resolution.unix_endpoints == unix_endpoints(topology, profile),
            "recovery_conflict", "The saved listeners differ from the recovery topology.")
    try:
        require_available(claims, reserved, observed)
    except DeployError as error:
        if error.code != "listener_conflict":
            raise
        raise DeployError(error.code, "Free the conflicting saved listener or reservation, then retry recover-apply.") from None
    projection = _feature_projection(entry, topology, profile, resolution.endpoints)
    require(canonical_digest(projection) == resolution.nginx_sha256, "recovery_conflict",
            "The saved listener projection differs from the recovery configuration.")


def feature_allocate(host, entry, topology, profile, operation_id, *, retained=None):
    """Lifecycle seam: inspect/reserve in memory; perform no writes/reloads."""
    reserved, observed = _feature_availability(host, entry, topology, profile, operation_id)
    roles = private_listeners(topology, profile)
    retained = tuple(retained or ())
    retained_keys = {(UnitIdentity(profile.instance_id, e.role, e.ordinal), e.listener) for e in retained}
    require(retained_keys <= set(roles) and len(retained_keys) == len(retained),
            "network_scope", "Retained endpoints must belong to the candidate declaration.")
    roles = [pair for pair in roles if pair not in retained_keys]
    endpoints = retained + allocate_private(profile.instance_id, roles, reserved, observed, wildcards=wildcard_listeners(topology))
    return endpoints, canonical_digest(_feature_projection(entry, topology, profile, endpoints))


def _feature_exit(host, inventory, units, *, observe_unit=None):
    """Observe systemd jobs, control processes, the full cgroup and admitted helpers."""
    admission, _ = _feature_owners()
    from contracts import HelperInvocation
    from services import stopped_unit
    def manager(unit):
        try:
            return (observe_unit or stopped_unit)(host, unit)
        except DeployError as error:
            if error.code != "feature_stop_unverified":
                raise
            raise DeployError("network_backend_alive", "Workload, control-process or queued-job exit is unproven.") from None
    observations = {}
    for role, unit in units.items():
        before = manager(unit)
        require(manager(unit) == before, "network_backend_alive", "Unit state changed during exit observation.")
        observations[role] = before
    store = admission.AdmissionStore(host, inventory.profile.instance_id)
    root = admission.protected_path(host, store.runtime / "admitted", "directory")
    count = 0
    for directory in admission._entries(root):
        for path in admission._entries(admission.protected_path(host, directory, "directory")):
            if path.suffix != ".json":
                continue
            count += 1
            require(count <= 4096, "network_backend_alive", "Admitted invocation inventory exceeds its bound.")
            try:
                receipt = admission.read_owned(host, path, HelperInvocation.parse)
            except DeployError as error:
                if error.code == "admission_missing" and not path.exists():
                    continue
                raise
            except FileNotFoundError:
                continue
            require(receipt.unit.instance_id == inventory.profile.instance_id and
                    receipt.unit.record_key == directory.name and receipt.process.invocation_id == path.stem,
                    "network_scope", "Foreign admitted invocation.")
            if receipt.unit in units and receipt.boot_id == admission.boot_id(host):
                require(not admission.executor_alive(host, receipt.process, strict=True),
                        "network_backend_alive", "An admitted helper remains alive.")
    return dict(zip(unit_selection_names(observations), observations.values()))


def copy_public_bindings(profile, identity):
    return tuple((name, replace(binding, ports=(binding.ports[identity.ordinal - 1],)))
                 for name, binding in profile.listeners if name.split(".")[0] == identity.role)


def _transition_scope(host, entry, transition, resolution, units):
    from contracts import HostTransition, RuntimeResolution
    transition = HostTransition.parse(record_document(transition))
    resolution = RuntimeResolution.parse(record_document(resolution))
    inventory = _feature_inventory(host, entry, resolution.id)
    old = _feature_inventory(host, entry, transition.old_resolution_id)
    affected = set(transition.affected_units)
    all_units = {**old.units, **inventory.units}
    scoped = {name: unit for name, unit in all_units.items() if name in affected}
    require(transition.instance_id == inventory.profile.instance_id
            and transition.candidate_resolution_id == resolution.id
            and (transition.current_private_revision == old.resolution.private_revision or
                 # A first release whose review brought a secret starts one revision below its only resolution.
                 old.resolution.id == resolution.id
                 and transition.current_private_revision + 1 == resolution.private_revision)
            and entry["configuration_revision"] in (transition.current_private_revision, resolution.private_revision)
            and transition.plan_sha256 == resolution.deployment_sha256 and inventory.resolution == resolution
            and isinstance(units, dict) and units in (scoped, all_units)
            and affected == set(scoped)
            and all(u == (inventory.specs.get(u) or old.specs[u]).identity for u in transition.affected_units),
            "network_scope", "Closure requires the exact affected transition units.")
    retained = set(all_units) - affected
    require(retained <= old.units.keys() & inventory.units.keys(),
            "network_scope", "Added and removed roles must be affected by the transition.")
    for name in retained:
        require(old.specs[name] == inventory.specs[name]
                and tuple(e for e in old.resolution.endpoints if (e.role, e.ordinal) == (name.role, name.ordinal)) == tuple(e for e in resolution.endpoints if (e.role, e.ordinal) == (name.role, name.ordinal))
                and tuple(e for e in old.resolution.unix_endpoints if (e.role, e.ordinal) == (name.role, name.ordinal)) == tuple(e for e in resolution.unix_endpoints if (e.role, e.ordinal) == (name.role, name.ordinal))
                and tuple(e.sha256 for e in old.resolution.environments if e.role == name.role) == tuple(e.sha256 for e in resolution.environments if e.role == name.role)
                and tuple(c for c in public_claims(old.profile) if c.identity == name) == tuple(c for c in public_claims(inventory.profile) if c.identity == name)
                and copy_public_bindings(old.profile, name) ==
                    copy_public_bindings(inventory.profile, name),
                "network_retained_changed", "Retained roles must have identical effective inputs and exposure.")
    admission, _ = _feature_owners()
    store = admission.AdmissionStore(host, transition.instance_id)
    selection, selected = store._selection()
    require(selected == resolution and selection.admission.operation_id == transition.operation_id,
            "network_selection", "Closure is not for the selected operation.")
    return transition, inventory, old, scoped, retained


def _retained_state(host, inventory, names, *, processes=True):
    """Observe concrete units, retaining the original keys for singleton evidence."""
    from release import service
    import edge
    admission, _ = _feature_owners()
    result = {}
    root = host.paths.p(edge.RUNTIME + "/" + inventory.profile.instance_id)
    for name in sorted(names):
        process = {}
        if processes:
            process["process"] = service(host, inventory.units[name])
            require(process["process"]["ActiveState"] in ("active", "inactive", "failed"),
                    "network_retained_changed", "Retained units must have stable process identities.")
        files = {path.name: admission.protected_path(host, path, "file").read_text()
                 for path in root.glob("*.conf") if (name.role == "http" and path.name == "http-open.conf")
                 or edge.route_belongs_to(path.name, name)}
        result[name] = {"spec": record_document(inventory.specs[name]), **process, "exposure": files}
    return dict(zip(unit_selection_names(result), result.values()))


def feature_withdraw(host, entry, transition, resolution, units, *, cleanup=False):
    """Record scoped ingress withdrawal without claiming backend exit.

    Cleanup opens nothing, so a kept unit may end or restart before or while it runs.
    Its evidence leaves their processes out, and an opening refuses such evidence.
    """
    import edge
    import firewall
    import recovery_rehearsal
    if recovery_rehearsal.active(entry):
        return recovery_rehearsal.withdraw(host, entry, transition, resolution, units)
    import json
    from contracts import DeployError
    transition, inventory, old, scoped, retained = _transition_scope(host, entry, transition, resolution, units)
    resolution = inventory.resolution
    admission, _ = _feature_owners()
    _, history = _feature_history(host)
    claims = tuple(dict.fromkeys(c for inv in (old, inventory) for c in public_claims(inv.profile) if c.identity in scoped))
    # Runtime exposure, not enablement alone, determines what must be preserved.
    before = _retained_state(host, old, retained, processes=not cleanup)
    exposed = set(unit_selection_identities(transition.instance_id,
                  (name for name, observation in before.items() if observation["exposure"])))
    retained_claims = tuple(c for c in public_claims(old.profile) if c.identity in exposed)
    request = record_document(replace(transition, closure_id=None))
    context = canonical_digest({"transition": request, "units": dict(zip(unit_selection_names(scoped), scoped.values())),
                                "old": record_document(old.resolution), "candidate": record_document(resolution)})
    path = admission.protected_path(host, host.paths.p(f"/var/lib/foundry/network/{transition.instance_id}/withdrawal.json"), "file")
    previous = admission.read_owned(host, path, lambda value: value) if path.exists() else None
    boot = firewall.boot_id(host)
    same = previous and previous.get("context") == context and previous.get("boot_id") == boot
    if same:
        require(isinstance(previous.get("workers"), list) and 0 < len(previous["workers"]) <= 4096
                and all(isinstance(w, list) and len(w) == 2 and all(type(n) is int and n > 0 for n in w)
                        for w in previous["workers"]), "network_withdrawal", "Invalid retained worker identities.")
    workers = {tuple(w) for w in previous["workers"]} if same else set()
    if same and "retained" in previous:
        kept = {name: {key: value for key, value in state.items() if key != "process"}
                for name, state in previous["retained"].items()} if cleanup else previous["retained"]
        require(kept == before, "network_retained_changed", "Retained units changed during the transition.")
    withdrawn = False
    if same and previous.get("state") == "complete":
        try:
            if inventory.identity("http") in scoped:
                _feature_http(host, entry, inventory, history, closed=True, write=False)
            firewall.observe(host, transition.instance_id, claims, retained_claims=retained_claims, bindings=old.profile.listeners)
            edge.observe_projection(host, transition.instance_id, unit_selection_names(scoped))
            withdrawn = True
        except DeployError as error:
            if error.code not in ("network_not_withdrawn", "firewall_drift", "nginx_projection_drift"):
                raise
    if not withdrawn:
        def record(state):
            require(0 < len(workers) <= 4096, "network_withdrawal", "Nginx worker observation exceeds its bound.")
            host.owned_write(path, json.dumps({"context": context, "boot_id": boot, "workers": sorted(workers),
                                              "state": state, "retained": before}) + "\n", mode=0o600)
        workers.update(edge._worker_identities(host))
        record("in_progress")
        firewall.withdraw(host, transition.instance_id, claims, retained_claims=retained_claims, bindings=old.profile.listeners)
        edge.retain_global_references(host)
        workers.update(edge._worker_identities(host))
        record("in_progress")
        if inventory.identity("http") in scoped:
            _feature_http(host, entry, inventory, history, closed=True)
        # Somebody else can reload nginx after the observation above. That worker has the old routes too.
        workers.update(edge.withdraw(host, transition.instance_id, unit_selection_names(scoped)).replaced)
        record("complete")
    require(_retained_state(host, inventory, retained, processes=not cleanup) == before,
            "network_retained_changed", "Withdrawal changed a retained unit or route.")
    fw = firewall.observe(host, transition.instance_id, claims, retained_claims=retained_claims, bindings=old.profile.listeners)
    ng = edge.observe_projection(host, transition.instance_id, unit_selection_names(scoped))
    return ingress_evidence(transition.operation_id, boot, old.resolution, resolution,
                            transition.affected_units, canonical_digest(before), fw, ng, claims=claims)


def _require_free_backends(host, scoped, *inventories):
    claims = {c for inv in inventories for c in private_claims(inv.profile.instance_id, inv.resolution, inv.topology)
              if c.identity in scoped}
    if not claims:
        return
    sockets = observe_sockets(host)
    require(not any(conflicts(reservation_socket(c), s.socket) for c in claims
                    for s in sockets), "network_backend_alive", "An affected candidate endpoint is occupied.")


class BootExit:
    """Invocation-local observations made under the boot admission interlock."""
    def __init__(self, store, invocation, previous, account, deadline):
        self.store, self.invocation, self.previous = store, invocation, previous
        self.account, self.deadline = account, deadline
        self.witness = None

    def check(self, host, inventory):
        from host import ObservationBudget
        try:
            with ObservationBudget(self.deadline) as budget:
                budget.check()
                return require_boot_quiescent(host, inventory, self)
        except DeployError as error:
            if error.code != "feature_stop_unverified":
                raise
            raise DeployError("network_backend_alive", "Cannot prove the selected workloads are quiescent.") from None
        except (KeyError, TypeError, ValueError, IndexError, OSError) as error:
            raise DeployError("boot_observation_unavailable", "Boot exit observation is incomplete.") from error


def require_boot_quiescent(host, inventory, proof):
    from contracts import HelperInvocation
    import admission
    import services
    store, invocation = proof.store, proof.invocation
    waiting = {}
    def observe(machine, unit):
        values = services._unit_exit(machine, unit, proof.deadline)
        job = values.get("Job")
        if job not in ("", "0"):
            require(job and job.isdecimal() and int(job) > 0 and values["LoadState"] == "loaded"
                    and values["ActiveState"] == "inactive", "feature_stop_unverified", "Unexpected workload job.")
            waiting[unit] = job
        return values
    inventories = (proof.previous, inventory) if proof.previous else (inventory,)
    units = {name: unit for inv in inventories for name, unit in inv.units.items()}
    exits = _feature_exit(host, inventory, units, observe_unit=observe)
    witness = services.boot_job_witness(host, invocation, waiting, inventory.units.values())
    if proof.witness is None:
        proof.witness = witness
    require(witness == proof.witness, "network_backend_alive", "Workload jobs changed during boot.")
    boot = admission.boot_id(host)
    for unit in units:
        root = admission.protected_path(host, host.paths.p(admission.RUNTIME_PINS) / store.instance_id /
                                        unit.record_key, "directory")
        for path in admission._entries(root):
            if not admission.RECEIPT_ENTRY.fullmatch(path.name):
                continue
            pin = store._record(path, lambda value: HelperInvocation.parse(value["helper"]), unit, path.stem)
            if pin and pin != invocation and pin.boot_id == boot:
                require(not admission.executor_alive(host, pin.process, strict=True),
                        "network_backend_alive", "A pinned helper remains alive.")
    import unix_sockets
    for endpoint in {ep for inv in inventories for ep in inv.resolution.unix_endpoints}:
        unix_sockets.require_quiescent(host, endpoint, *proof.account)
    _require_free_backends(host, units, *inventories)
    return exits


def feature_close(host, entry, transition, resolution, units, *, boot_proof=None, cleanup=False):
    """Prove scoped backend exit and reference isolation after withdrawing ingress.

    A connection to any site of this nginx keeps an old worker with the routes it was started with. That only
    matters when a unit starts again on an address of those routes, so only then does this wait and refuse.
    """
    import edge
    import recovery_rehearsal
    if recovery_rehearsal.active(entry):
        return recovery_rehearsal.close(host, entry, transition, resolution, units, boot_proof=boot_proof)
    evidence = feature_withdraw(host, entry, transition, resolution, units, cleanup=cleanup)
    transition, inventory, _, scoped, retained = _transition_scope(host, entry, transition, resolution, units)
    resolution = inventory.resolution
    exits = boot_proof.check(host, inventory) if boot_proof else _feature_exit(host, inventory, scoped)
    admission, _ = _feature_owners()
    path = host.paths.p(f"/var/lib/foundry/network/{transition.instance_id}/withdrawal.json")
    previous_workers = {tuple(w) for w in admission.read_owned(host, path, lambda value: value)["workers"]}
    candidate = tuple(e for e in resolution.endpoints if UnitIdentity(transition.instance_id, e.role, e.ordinal) in scoped)
    wildcards = wildcard_listeners(inventory.topology)
    # The journal of an exposure names every endpoint of its resolution, also those that nginx has no route to.
    routed = {("http", "http"), *(tuple(name.split(".")) for name, _ in inventory.profile.listeners)}
    earlier = (*edge.captured_references(host), *(e for e in edge.retained_references(host, transition.instance_id)
                                                  if e not in candidate or (e.role, e.listener) in routed))
    retired = []
    if referenced_endpoints(candidate, earlier, wildcards):
        deadline = time.monotonic() + (0 if cleanup else 10)
        while previous_workers & set(edge._worker_identities(host)) and time.monotonic() < deadline:
            time.sleep(.05)
        if not previous_workers & set(edge._worker_identities(host)):
            earlier, retired = (), sorted(previous_workers)
        require(cleanup or not earlier, "network_old_workers", "Old nginx sessions can still reach a reused backend.")
    references = (*edge.upstream_references(host), *earlier)
    _require_free_backends(host, scoped, inventory)
    require(canonical_digest(_retained_state(host, inventory, retained, processes=not cleanup)) == evidence.retained_units_sha256,
            "network_retained_changed", "Retained workloads changed before complete closure.")
    proof = canonical_digest({"transition": record_document(replace(transition, closure_id=None)), "boot_id": evidence.boot_id,
                              "units": exits, "retired_workers": retired})
    return complete_closure(evidence, resolution, backend_exit_sha256=proof, reserved=candidate, old_references=references,
                            wildcards=wildcards, starts=not cleanup)


def feature_open(host, entry, resolution, evidence, *, deadline=None, proved_at=None):
    """Verify the enabled, unheld graph and open only the proven affected scope.

    proved_at is when the caller finished watching the whole running set for a stability window.
    """
    import edge
    import recovery_rehearsal
    if recovery_rehearsal.active(entry):
        recovery_rehearsal.observe(host, entry, _feature_inventory(host, entry, resolution.id))
        return True
    import firewall
    import certificates
    from contracts import AdmissionDisposition, HelperInvocation, RuntimeResolution
    from release import READINESS_SECONDS, STABILITY_SECONDS
    deadline = time.monotonic() + READINESS_SECONDS if deadline is None else deadline
    resolution = RuntimeResolution.parse(record_document(resolution))
    evidence = ClosureEvidence.parse(record_document(evidence))
    admission, services = _feature_owners()
    inventory = _feature_inventory(host, entry, resolution.id)
    store = admission.AdmissionStore(host, inventory.profile.instance_id)
    affected = set(evidence.units)
    retained_units = set(inventory.units) - affected
    selection, _ = store._selection()
    enabled = set(services.enabled_units(host, inventory.units)) - set(unit_selection_identities(inventory.profile.instance_id, selection.maintenance_holds))
    configured_enabled = set(enabled)
    attempt = store._operations().get(selection.admission.operation_id, {})
    if selection.admission.disposition is AdmissionDisposition.PENDING and "running_roles" in attempt:
        require(set(unit_selection_identities(inventory.profile.instance_id, attempt["running_roles"])) <= enabled, "network_selection", "Enablement changed during configuration publication.")
        enabled = set(unit_selection_identities(inventory.profile.instance_id, attempt["running_roles"]))
    inventory.start_order(enabled)
    opening = enabled & affected
    retained = _retained_state(host, inventory, retained_units)
    require(inventory.resolution == resolution and evidence.stage is ClosureStage.APPLICATION_CLOSED
            and evidence.boot_id == firewall.boot_id(host) and evidence.candidate_resolution_id == resolution.id
            and all(u.instance_id == inventory.profile.instance_id for u in evidence.units)
            and {e for e in resolution.endpoints if UnitIdentity(inventory.profile.instance_id, e.role, e.ordinal) in affected} <= set(evidence.endpoints)
            and canonical_digest(retained) == evidence.retained_units_sha256,
            "network_selection", "Opening requires current closure and unchanged retained units.")
    registry, history = _feature_history(host)
    projection = _feature_projection(entry, inventory.topology, inventory.profile, resolution.endpoints)
    require(canonical_digest(projection) == resolution.nginx_sha256, "network_projection", "Selected nginx projection digest differs.")
    exposed = set(unit_selection_identities(inventory.profile.instance_id,
                  (name for name, state in retained.items() if state["exposure"])))
    retained_claims = tuple(c for c in public_claims(inventory.profile) if c.identity in exposed)
    claims = tuple(c for c in public_claims(inventory.profile) if c.identity in opening)
    def authorize(*, opened=False):
        """Prove the whole set before and after each step. One ready sample is enough while the set was last seen
        ready within a stability window; after a slower step, such as issuing a certificate, it is watched for a
        whole window again. The last call always does that, under public traffic."""
        nonlocal proved_at
        selection, selected = store._selection()
        require(selected == resolution and selection.admission.operation_id == evidence.operation_id
                and configured_enabled == set(services.enabled_units(host, inventory.units)) - set(unit_selection_identities(inventory.profile.instance_id, selection.maintenance_holds))
                and admission.read_owned(host, store.runtime / "boot.json", ClosureEvidence.parse) == evidence
                and canonical_digest(_retained_state(host, inventory, retained_units)) == evidence.retained_units_sha256,
                "network_selection", "Opening authority or retained workloads changed.")
        owners = {}
        for role in sorted(enabled):
            unit = inventory.units[role]
            output = host.run(["systemctl", "show", unit, "--property=MainPID,InvocationID", "--no-pager"], timeout=5).stdout
            values = dict(line.split("=", 1) for line in output.splitlines() if "=" in line)
            invocation_id = values.get("InvocationID", "")
            require(re.fullmatch(r"[a-f0-9]{32}", invocation_id) is not None, "network_invocation", "Missing service invocation.")
            invocation = admission.read_owned(host, store.runtime / "admitted" / role.record_key / (invocation_id + ".json"), HelperInvocation.parse)
            require(invocation.unit == inventory.specs[role].identity
                    and invocation.unit_spec_sha256 == canonical_digest(record_document(inventory.specs[role]))
                    and str(invocation.process.pid) == values.get("MainPID") and admission.executor_alive(host, invocation.process),
                    "network_invocation", "The selected admitted process is not the running workload.")
            permit = None
            if selection.admission.disposition is AdmissionDisposition.PENDING and role in affected:
                permit = contract_uuid(admission.protected_path(host, store.runtime / "active-permit", "file").read_text())
            with store.preparation(invocation, permit_id=permit) as authorized:
                require(authorized == resolution, "network_readiness", "Selected workload admission is unverified.")
            owners[role] = process_members(host, unit)
        recent = proved_at is not None and time.monotonic() - proved_at <= STABILITY_SECONDS
        require(not enabled or services.wait_ready_set(host, inventory, enabled, deadline, retained=recent and not opened),
                "network_readiness", "The complete enabled set did not remain ready.")
        proved_at = time.monotonic()
        private = tuple(c for c in private_claims(inventory.profile.instance_id, resolution, inventory.topology) if c.identity in enabled)
        observed = tuple(s for s in observe_sockets(host) if any(conflicts(s.socket, reservation_socket(claim)) for claim in private))
        require(not ownership_findings(private, observed, owners), "network_readiness", "Private listener ownership is unverified.")
        return True
    try:
        authorize()
        history = [inv for _, inv in history if inv.profile.instance_id == inventory.profile.instance_id]
        # Only the opening resolution names hosts: a launch that was merely reviewed grants no TLS name,
        # and names already issued are retained by the certificate claim.
        certificates.ensure_hostnames(host, registry, entry, (inventory.profile,), topologies=(inventory.topology,))
        if inventory.identity("http") in opening:
            _feature_http(host, entry, inventory, tuple((entry, inv) for inv in history), closed=False)
        closed = firewall.observe(host, inventory.profile.instance_id, claims,
                                  retained_claims=retained_claims, bindings=inventory.profile.listeners)
        edge.open_runtime(host, inventory.profile, resolution, entry["certificate"]["lineage"], unit_selection_names(opening),
                          topology=inventory.topology, authorize=authorize)
        if any(policy.tls == "edge" for name, policy in public_policies(inventory.profile, inventory.topology).items()
               if name.split(".")[0] in role_names(opening)):
            certificates.verify_network_postcondition(host, entry)
        firewall.open_runtime(host, inventory.profile.instance_id, claims, inventory.profile.listeners,
                              closed_sha256=closed.sha256, authorize=authorize, retained_claims=retained_claims)
        authorize(opened=True)
        expected = {name: value for name, value in projection.items() if name != "http"
                    and any(edge.route_belongs_to(name, identity) for identity in opening)}
        if inventory.identity("http") in opening:
            expected["http-open.conf"] = '\"\" 1;\n'
        edge.observe_projection(host, inventory.profile.instance_id, unit_selection_names(opening), expected=expected)
        observed = tuple(s for s in observe_sockets(host) if any(conflicts(s.socket, claim.socket) for claim in claims))
        require(not ownership_findings(claims, observed, {"nginx": process_members(host, "nginx.service")}, edge_verified=True),
                "public_opening_unverified", "Public sockets do not belong to the selected nginx projection.")
        firewall.observe(host, inventory.profile.instance_id, claims, bindings=inventory.profile.listeners,
                         opened=True, retained_claims=retained_claims)
        return True
    except Exception:
        try:
            firewall.withdraw(host, inventory.profile.instance_id, claims,
                              retained_claims=retained_claims, bindings=inventory.profile.listeners)
        finally:
            edge.withdraw(host, inventory.profile.instance_id, unit_selection_names(opening))
        raise


def feature_observe_open(host, entry, inventory, running):
    """Read-only recovery postcondition: exact routes, firewall and public owners."""
    import edge
    import firewall
    running = set(running)
    projection = _feature_projection(entry, inventory.topology, inventory.profile, inventory.resolution.endpoints)
    require(canonical_digest(projection) == inventory.resolution.nginx_sha256,
            'network_projection', 'Recovered network projection differs from its resolution.')
    expected = {name: value for name, value in projection.items() if name != 'http'
                and any(edge.route_belongs_to(name, identity) for identity in running)}
    if inventory.identity('http') in running:
        expected['http-open.conf'] = '"" 1;\n'
    edge.observe_projection(host, inventory.profile.instance_id, unit_selection_names(inventory.units), expected=expected)
    _feature_http(host, entry, inventory, (), closed=inventory.identity('http') not in running, write=False)
    claims = public_claims(inventory.profile)
    opened = tuple(c for c in claims if c.identity in running)
    closed = tuple(c for c in claims if c.identity not in running)
    if closed:
        firewall.observe(host, inventory.profile.instance_id, closed, bindings=inventory.profile.listeners, retained_claims=opened)
    else:
        firewall.observe(host, inventory.profile.instance_id, opened, bindings=inventory.profile.listeners, opened=bool(opened))
    if opened:
        observed = tuple(s for s in observe_sockets(host) if any(conflicts(c.socket, s.socket) for c in opened))
        require({c.socket for c in opened} <= {s.socket for s in observed} and
                not ownership_findings(opened, observed, {'nginx': process_members(host, 'nginx.service')}, edge_verified=True),
                'public_opening_unverified', 'Recovered public listeners differ from their owned exposure.')
    return True
