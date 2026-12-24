"""Public listeners of services on the host that Foundry does not manage.

A profile declares them. A report then accepts such a public socket only while every process that holds it
belongs to the declared systemd service. Nothing here starts, stops, configures or firewalls that service.
"""
from dataclasses import dataclass
import ipaddress
import re

from contracts import DeployError, PREFIX, REDIS_UNIT, contract_int, contract_name, contract_object, require
from firewall import PUBLIC_PORTS

MAX_LISTENERS, MAX_ADDRESSES = 32, 16
SERVICE = re.compile(r"(?!-)[A-Za-z0-9:_.\\-]+(?:@[A-Za-z0-9:_.\\-]+)?\.service")
FOUNDRY_SERVICE = re.compile(rf"{PREFIX}-.+|nginx\.service|{re.escape(REDIS_UNIT)}|postgresql@[0-9]+-{PREFIX}\.service")


def _refuse(detail):
    raise DeployError("invalid_profile", detail)


def reachable(address):
    """An IPv4 address that an IPv6 socket holds is reachable at the IPv4 address only."""
    value = ipaddress.ip_address(address)
    return str(getattr(value, "ipv4_mapped", None) or value)


def _address(value):
    try:
        address = ipaddress.ip_address(value) if isinstance(value, str) else None
    except ValueError:
        address = None
    if (address is None or str(address) != value or "%" in value or address.is_loopback
            or getattr(address, "ipv4_mapped", None) is not None):
        _refuse("addresses are the IP addresses on which the service listens, in their short form and without a zone. "
                "A loopback address is not public.")
    return value


@dataclass(frozen=True)
class ExternalListener:
    name: str
    service: str
    transport: str
    addresses: tuple[str, ...]
    first: int
    last: int
    on_demand: bool

    @classmethod
    def parse(cls, name, value):
        try:
            contract_object(value, ("service", "transport", "addresses"), ("port", "port_range"))
        except DeployError:
            value = {}
        if ("port" in value) == ("port_range" in value):
            _refuse("declare service, transport, addresses and either port or port_range.")
        service, transport, addresses = value["service"], value["transport"], value["addresses"]
        if not isinstance(service, str) or len(service) > 255 or not SERVICE.fullmatch(service):
            _refuse("service is the full name of a systemd service, such as coturn.service.")
        if FOUNDRY_SERVICE.fullmatch(service):
            _refuse(f"{service} is managed by Foundry. The topology and the profile's listeners declare its public ports.")
        if transport not in ("tcp", "udp"):
            _refuse('transport is "tcp" or "udp".')
        if not isinstance(addresses, list) or not 1 <= len(addresses) <= MAX_ADDRESSES:
            _refuse(f"addresses is a list of 1 to {MAX_ADDRESSES} IP addresses.")
        addresses = tuple(_address(item) for item in addresses)
        if len(set(addresses)) != len(addresses):
            _refuse("addresses names one address twice.")
        try:
            if "port" in value:
                first = last = contract_int(value["port"], 1, 65535)
            else:
                contract_object(value["port_range"], ("first", "last"))
                first = contract_int(value["port_range"]["first"], 1, 65535)
                last = contract_int(value["port_range"]["last"], first, 65535)
        except DeployError:
            _refuse("port is a number from 1 to 65535, and port_range an object with such a first and last.")
        if transport == "tcp" and any(first <= port <= last for port in PUBLIC_PORTS):
            _refuse("a report never judges the TCP ports 22, 80 and 443, so they cannot be declared.")
        return cls(name, service, transport, addresses, first, last, "port_range" in value)

    def ports(self):
        return {"port_range": {"first": self.first, "last": self.last}} if self.on_demand else {"port": self.first}

    def describe(self, address, port=None):
        number = port or (f"{self.first}-{self.last}" if self.on_demand else self.first)
        return f"{self.transport} [{address}]:{number}"


def parse(value):
    """Validate the optional external_listeners object of an environment profile."""
    if not isinstance(value, dict) or len(value) > MAX_LISTENERS:
        _refuse(f"external_listeners is an object with at most {MAX_LISTENERS} named listeners.")
    result = []
    for name, item in sorted(value.items()):
        try:
            contract_name(name)
        except DeployError:
            _refuse("The name of an external listener has lowercase letters, digits, '-' and '_', and starts with a letter.")
        try:
            listener = ExternalListener.parse(name, item)
        except DeployError as error:
            _refuse(f"External listener {name}: {error.detail}")
        for other in result:
            if (other.transport == listener.transport and other.first <= listener.last and listener.first <= other.last
                    and set(other.addresses) & set(listener.addresses)):
                _refuse(f"The external listeners {other.name} and {name} declare the same socket.")
        result.append(listener)
    return tuple(result)


def declared(profile):
    return parse(profile.get("external_listeners", {}))


def require_disjoint(profile, public_ports):
    """A public port of this instance's own roles has one owner, nginx."""
    for listener in declared(profile):
        if listener.transport == "tcp" and any(listener.first <= port <= listener.last for port in public_ports):
            _refuse(f"The external listener {listener.name} declares a port that listeners already binds.")


def reservations(profiles):
    """The fixed TCP ports of declared services. Foundry chooses none of them for a role of its own."""
    from listeners import ListenerClaim, SocketIdentity
    return tuple(ListenerClaim(profile["instance_id"], "external", listener.name, 1,
                               SocketIdentity("tcp", ipaddress.ip_address(address).version, address, listener.first),
                               listener.service)
                 for profile in profiles for listener in declared(profile)
                 if listener.transport == "tcp" and not listener.on_demand for address in listener.addresses)


def changes(before, after):
    """Describe a changed declaration for a review: it decides what a report accepts."""
    old = {listener.name: listener for listener in declared(before)}
    new = {listener.name: listener for listener in declared(after)}
    result = []
    for name in sorted(old.keys() | new.keys()):
        if old.get(name) == new.get(name):
            continue
        listener = new.get(name, old.get(name))
        sockets = ", ".join(listener.describe(address) for address in listener.addresses)
        result.append(f"A report accepts {sockets} ({name}) while only {listener.service} holds it. "
                      "Foundry does not start, stop, configure or firewall that service." if name in new else
                      f"A report no longer accepts {sockets} ({name}) of {listener.service}.")
    return result


class HostListeners:
    """The declared external listeners of all instances on a host, and what one report has proven of them."""

    def __init__(self, host, registry):
        self.host, self.rows, self.findings = host, [], []
        self._declared = [(instance_id, listener) for instance_id, entry in sorted(registry["instances"].items())
                          for listener in declared(entry["profile"])]
        self._listeners = {}
        for instance_id, listener in self._declared:
            for address in listener.addresses:
                self._listeners.setdefault((listener.transport, address), []).append((instance_id, listener))
        self._members, self._read_again = {}, set()

    def _matching(self, socket):
        candidates = self._listeners.get((socket.transport, reachable(socket.address)), ())
        return [(instance_id, listener) for instance_id, listener in candidates if listener.first <= socket.port <= listener.last]

    def _read(self, service):
        from host import OperationTimeout
        from listeners import process_members
        try:
            self._members[service] = process_members(self.host, service)
        except OperationTimeout:
            raise
        except (DeployError, OSError, ValueError):
            self._members[service] = frozenset()

    def _holds(self, service, pids):
        """Every process that has the socket open belongs to the service. An unknown holder proves nothing."""
        if not pids:
            return False
        if service not in self._members:
            self._read(service)
        if not set(pids) <= self._members[service] and service not in self._read_again:
            # The service can have started a process since the first look.
            self._read_again.add(service)
            self._read(service)
        return set(pids) <= self._members[service]

    def accepts(self, observed):
        return any(self._holds(listener.service, observed.pids) for _, listener in self._matching(observed.socket))

    def observe(self):
        """Compare every declaration with the sockets of the host. Without a declaration this runs no command."""
        import listeners
        if not self._declared:
            return self
        found = {}
        for item in listeners.observe_sockets(self.host):
            for instance_id, listener in self._matching(item.socket):
                found.setdefault((instance_id, listener.name, reachable(item.socket.address)), []).append(item)
        for instance_id, listener in self._declared:
            for address in listener.addresses:
                held, foreign = [], None
                for item in found.get((instance_id, listener.name, address), ()):
                    if self._holds(listener.service, item.pids):
                        held.append(item)
                    elif foreign is None:
                        processes = listeners.socket_processes(self.host, item.pids)
                        if listeners._network_client(self.host, item, processes):
                            continue  # A client of the system asks from a port that the kernel chose. No report judges it.
                        foreign = item
                        programs = listeners.process_names(processes) if item.pids else ["not visible to this report"]
                # A range names ports that the service opens when it needs them, so none has to be open now.
                state = "owner_unverified" if foreign else "verified" if held or listener.on_demand else "absent"
                self.rows.append({"instance_id": instance_id, "name": listener.name, "service": listener.service,
                                  "transport": listener.transport, "family": ipaddress.ip_address(address).version,
                                  "address": address, **listener.ports(),
                                  **({"open_ports": len({item.socket.port for item in held})} if listener.on_demand else {}),
                                  "state": state})
                if foreign:
                    detail = (f"{listener.name}: {listener.describe(address, foreign.socket.port)} is not proven to belong to "
                              f"{listener.service} alone; processes: {', '.join(programs)}.")
                elif state == "absent":
                    detail = f"{listener.name}: {listener.service} does not listen on {listener.describe(address)}."
                else:
                    continue
                self.findings.append({"code": "external_listener_" + state, "instance_id": instance_id, "detail": detail})
        return self


def observe(host, registry):
    return HostListeners(host, registry).observe()
