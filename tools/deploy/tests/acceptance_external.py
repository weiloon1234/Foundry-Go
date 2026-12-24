"""A service beside the applications that Foundry does not manage, with the public ports of a TURN server."""
import json
from pathlib import Path

from acceptance_support import run, wait_for

SERVICE, STRANGER = "acceptance-external.service", "acceptance-stranger.service"
PROGRAM = Path("/usr/local/lib/acceptance-external.py")
SOURCE = """import os, signal, socket, sys
held = [socket.socket(socket.AF_INET, kind) for kind in (socket.SOCK_STREAM, socket.SOCK_DGRAM, socket.SOCK_DGRAM)]
for item, port in zip(held, (5349, 3478, 50000)):
    item.bind((sys.argv[1], port))
held[0].listen()
os.fork()  # Every process of a service can hold its sockets.
signal.pause()
"""
SOCKETS = {("tcp", 5349), ("udp", 3478), ("udp", 50000)}


def _address():
    return run(["hostname", "-I"]).stdout.split()[0]


def start(unit=SERVICE):
    """Another unit stands for a stranger who took the ports of the declared service."""
    address = _address()
    PROGRAM.write_text(SOURCE)
    run(["systemd-run", "--quiet", "--collect", "--unit=" + unit, "/usr/bin/python3", str(PROGRAM), address])
    wait_for(lambda: all(f"{address}:{port} " in run(["ss", "-Hln", "--" + transport]).stdout for transport, port in SOCKETS),
             "The external service did not open its ports", timeout=30)


def stop(unit=SERVICE):
    run(["systemctl", "stop", unit])


def declaration():
    common = {"service": SERVICE, "addresses": [_address()]}
    return {"turn-tls": {**common, "transport": "tcp", "port": 5349}, "turn": {**common, "transport": "udp", "port": 3478},
            "turn-relay": {**common, "transport": "udp", "port_range": {"first": 49152, "last": 65535}}}


def observed():
    """The state of every declared listener, and the problems that a report as root names about such sockets."""
    value = json.loads(run(["/usr/local/bin/foundry-host-report"], check=False).stdout)
    network = value["host"]["network"]
    assert network["public_listeners"] is not None and network["external_listeners"] is not None
    states = {row["name"]: row["state"] for row in network["external_listeners"]}
    unexpected = {(p["socket"]["transport"], p["socket"]["port"]) for p in value["problems"] if p["code"] == "unexpected_public_listener"}
    return states, unexpected, sorted(p["code"] for p in value["problems"] if p["code"].startswith("external_listener"))


def assert_verified():
    assert observed() == (dict.fromkeys(declaration(), "verified"), set(), []), "The report did not accept the declared service"
