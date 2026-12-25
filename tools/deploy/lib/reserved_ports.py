"""Reserve the ports of the owned databases in the kernel, so that no outgoing connection receives one of them.

Both ports lie in the range of outgoing connections. PostgreSQL starts without an address whose port is taken, and
Redis does not start at all. A unit of its own runs before each start of the two services. Their own unit files stay
as they are, because every operation compares these with the recorded ones.
"""
import hashlib
from pathlib import Path

from contracts import check_path, require

UNIT = "foundry-ports.service"
PATH = "/etc/systemd/system/" + UNIT
MARKER = "# Foundry-owned port reservation\n"
STEP = "port_reservation"


def _unit(registry):
    """Render the unit for the allocated ports, or return None while a service has no finished allocation."""
    services = [(registry or {}).get("shared", {}).get(name) or {} for name in ("postgresql", "redis")]
    if any(service.get("state") != "ready" for service in services):
        return None
    content = (Path(__file__).resolve().parents[1] / "server/templates" / UNIT).read_text()
    for key, value in {"POSTGRES_UNIT": services[0]["unit"], "REDIS_UNIT": services[1]["unit"],
                       "PORTS": ",".join(str(service["port"]) for service in services)}.items():
        content = content.replace("@" + key + "@", value)
    return content


def migration(host, registry):
    """Describe the change that a tool upgrade makes, or return None when the unit is in place."""
    expected = _unit(registry)
    path = check_path(host.paths.p(PATH), "file")
    current = path.read_text() if path.exists() else None
    if expected is None or current == expected:
        return None
    require(current is None or current.startswith(MARKER), "port_reservation_ownership",
            f"A foreign file exists at {PATH}; administrator review required.")
    change = ({"action": "install"} if current is None else
              {"action": "replace", "from_sha256": hashlib.sha256(current.encode()).hexdigest()})
    return {"kind": STEP, "unit": UNIT, "changes": [{"path": PATH, **change}]}


def install(host, registry, *, reviewed=None, require_reviewed=False):
    """Write the unit and run it once. No database service restarts."""
    change = migration(host, registry)
    require(change is None or not require_reviewed or change == reviewed, "plan_changed",
            f"The port reservation at {PATH} no longer matches the approved upgrade plan.")
    expected = _unit(registry)
    if expected is None:
        return
    host.owned_write(host.paths.p(PATH), expected)
    host.run(["systemctl", "daemon-reload"])
    host.run(["systemctl", "enable", "--now", UNIT])
