#!/usr/bin/env python3
"""Opt-in numbered copies and host capabilities in the disposable harness.

Two scenarios, each on a fresh host of its own that the published baseline tools
prepared: "changes" covers restart, cold boot, maintenance and copy counts;
"removal" covers release retention, stop and restart, and refused boot jobs.
Use the ordinary deploy-acceptance archive. The artifact is a second, pinned copy
of that fixture's Linux artisan binary; no artifact network download is needed.
The archive verification and publication remain production code paths.
"""
from contextlib import ExitStack, closing, contextmanager
from dataclasses import asdict, replace
import argparse
import copy
import hashlib
import io
import ipaddress
import json
import os
from pathlib import Path
import pwd
import secrets
import select
import signal
import subprocess
import sys
import tarfile
import time
import tomllib
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from contracts import unit_selection_names
import artifacts
from contracts import HOST_PATHS, DeployError, ReleaseDeclaration, digest, read_json, valid_timestamp
from host import Host
from topology import parse_topology, parse_profile
from acceptance_support import (LAUNCHER, OPEN_CONNECTION, OPEN_CONNECTION_END, OPEN_CONNECTION_HELD, action, guard,
                                request, run, wait_for)
import acceptance_host as shared
import acceptance_network as network
import edge
import firewall
import listeners
import network_confinement
import services
import acceptance_accounts as accounts
import acceptance_copies_consumers
import acceptance_copies_ops
import acceptance_external as external

PORT = 8554
RELAY_BODY = "feature-relay-ready"
COPIES_ROLE = "copies"
COPIES_PROGRAM = '''import errno,http.server,json,os,socket,sys,tempfile,threading
from pathlib import Path
port,unix_path,cache,state,provider,ordinal=sys.argv[1:]
ordinal=int(ordinal)
state=Path(state)
state.mkdir(parents=True,exist_ok=True)
marker=state/'identity.json'
if not marker.exists():
 marker.write_text(json.dumps({'ordinal':ordinal,'created_pid':os.getpid()}))
assert json.loads(marker.read_text())['ordinal']==ordinal
unix=socket.socket(socket.AF_UNIX)
unix.bind(unix_path)
unix.listen()
def serve_unix():
 while True:
  connection,_=unix.accept()
  with connection:
   try: connection.sendall(str(ordinal).encode())
   except BrokenPipeError: pass
threading.Thread(target=serve_unix,daemon=True).start()
class Handler(http.server.BaseHTTPRequestHandler):
 def do_GET(self):
  if self.path not in ('/ready','/frame'):
   self.send_error(404)
   return
  frame_ready=None
  if self.path=='/frame':
   shared=Path(cache)/'frame.txt'
   frame_ready=shared.exists() and shared.read_bytes()==b'prepared-media'
  try:
   if self.path=='/ready':
    descriptor,probe=tempfile.mkstemp(prefix='.readiness-',dir=cache)
   else:
    descriptor=os.open(shared,os.O_WRONLY)
  except OSError as error:
   read_only=error.errno==errno.EROFS
  else:
   os.close(descriptor)
   if self.path=='/ready': os.unlink(probe)
   read_only=False
  with socket.socket(socket.AF_UNIX) as connection:
   connection.settimeout(3)
   connection.connect(provider)
   connection.sendall(b'ping')
   provider_ready=connection.recv(32)==b'unix-ready'
  result={'ordinal':ordinal,'pid':os.getpid(),'state':str(state),'unix':unix_path,'shared_read_only':read_only,'provider_ready':provider_ready}
  if frame_ready is not None: result['frame_ready']=frame_ready
  body=json.dumps(result).encode()
  self.send_response(200 if read_only and provider_ready and frame_ready is not False else 503)
  self.end_headers()
  self.wfile.write(body)
 def log_message(self,*args): pass
class Server(http.server.HTTPServer):
 address_family=socket.AF_INET6
 def server_bind(self):
  self.socket.setsockopt(socket.IPPROTO_IPV6,socket.IPV6_V6ONLY,0)
  super().server_bind()
Server(('::',int(port)),Handler).serve_forever()
'''
PEER_PROBE = r'''
import http.client, socket, sys
address, port, opened = sys.argv[1:]
try:
    connection = socket.create_connection((address, int(port)), timeout=2)
except OSError:
    sys.exit(2)
with connection:
    connection.settimeout(3)
    if opened == "yes":
        connection.sendall(b"GET /ready HTTP/1.1\r\nHost: relay.acceptance.invalid\r\nConnection: close\r\n\r\n")
        response = http.client.HTTPResponse(connection)
        response.begin()
        assert response.status == 200
        sys.stdout.buffer.write(response.read(128))
    else:
        print("CONNECTED")
'''

PROCFS_PROBE = r'''
import errno, json, os, sys
from pathlib import Path

def assert_denied(probe):
    for path in probe['paths']:
        for mode in (os.O_RDONLY, os.O_WRONLY):
            try:
                fd = os.open(path, mode)
            except OSError as error:
                assert error.errno in (errno.EACCES, errno.EPERM), (path, mode, error.errno)
            else:
                os.close(fd)
                raise AssertionError(('procfs file access succeeded', path, mode))
    for path in probe['links']:
        try:
            os.readlink(path)
        except OSError as error:
            assert error.errno in (errno.EACCES, errno.EPERM), (path, error.errno)
        else:
            raise AssertionError(('procfs link traversal succeeded', path))

def assert_host_denied(cache):
    for mode in (os.O_RDONLY, os.O_WRONLY):
        try:
            fd = os.open(cache + '/frame.txt', mode)
        except OSError as error:
            assert error.errno == errno.EACCES, (mode, error.errno)
        else:
            os.close(fd)
            raise AssertionError(('host cache access succeeded', mode))

if __name__ == '__main__':
    uid, namespace, mount_namespace, units, probe, cache = sys.argv[1:]
    assert os.geteuid() == int(uid) > 0
    assert os.readlink('/proc/self/ns/user') == namespace
    assert os.readlink('/proc/self/ns/mnt') == mount_namespace
    status = dict(line.split(':', 1) for line in Path('/proc/self/status').read_text().splitlines() if ':' in line)
    assert int(status['CapEff'].strip(), 16) == 0
    group = Path('/proc/self/cgroup').read_text()
    assert not any(unit in group for unit in json.loads(units)), 'Probe must run outside workload units'
    assert_denied(json.loads(probe))
    assert_host_denied(cache)
    print(os.getpid(), flush=True)
    assert sys.stdin.readline() == 'stop\n'
'''


@contextmanager
def host_account_helper(inventory, entry, cache, probe):
    """Keep the tested same-account host process alive until the unit probes finish."""
    process = subprocess.Popen(["runuser", "-u", entry["name"], "--", "python3", "-I", "-c", PROCFS_PROBE,
        str(entry["allocations"]["uid"]), os.readlink("/proc/self/ns/user"), os.readlink("/proc/self/ns/mnt"),
        json.dumps(list(inventory.units.values())), json.dumps(probe), cache],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, start_new_session=True)
    try:
        assert select.select([process.stdout], [], [], 10)[0], "Host helper did not become ready"
        ready = os.read(process.stdout.fileno(), 64)
        assert ready.endswith(b"\n") and ready.strip().isdigit(), "Host helper failed its isolation checks"
        pid = int(ready)
        assert pid > 0
        yield pid
        assert process.poll() is None, "Host helper exited during the probes"
    finally:
        try:
            process.communicate(b"stop\n", timeout=5)
        except BaseException:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.communicate(timeout=5)
            raise
    assert process.returncode == 0, "Host helper failed to exit cleanly"


def procfs_targets(pid, cache, cwd):
    prefix = f"/proc/{pid}"
    target = cache + "/frame.txt"
    return {"paths": [prefix + "/root" + target, prefix + "/cwd/" + os.path.relpath(target, cwd)],
            "links": [prefix + "/root", prefix + "/cwd", prefix + "/fd/1"]}


def assert_procfs_isolation(host, inventory, entry, cache):
    import fcntl
    import http.client
    import release
    import socket
    import struct
    observed = {name: release.service(host, unit) for name, unit in inventory.units.items()}
    namespaces, probes = {}, {}
    for role, state in observed.items():
        pid = int(state["MainPID"])
        assert pid > 0 and state["process"] and pid in listeners.process_members(host, inventory.units[role])
        namespace = f"/proc/{pid}/ns/user"
        namespaces[role] = os.readlink(namespace)
        if inventory.specs[role].bindings.shared_directories:
            assert namespaces[role] != os.readlink("/proc/self/ns/user")
            # NS_GET_OWNER_UID: systemd, not the instance UID, must own the namespace.
            with open(namespace, "rb") as file:
                assert struct.unpack("I", fcntl.ioctl(file.fileno(), 0xb704, struct.pack("I", 0)))[0] == 0
        else:
            assert namespaces[role] == os.readlink("/proc/self/ns/user"), "Ungranted role must retain the host user namespace"
        status = dict(line.split(":", 1) for line in Path(f"/proc/{pid}/status").read_text().splitlines() if ":" in line)
        assert set(status["Uid"].split()) == {str(entry["allocations"]["uid"])}
        assert set(status["Gid"].split()) == {str(entry["allocations"]["gid"])}
        assert int(status["CapEff"].strip(), 16) == int(status["CapBnd"].strip(), 16) == 0
        if role.role not in ("http", "relay"):
            continue
        probe = procfs_targets(pid, cache, os.readlink(f"/proc/{pid}/cwd"))
        # Positive controls reject bogus paths and vanished targets. Preserve '..'
        # in the cwd route: it must resolve through the peer's procfs link first.
        for path in probe["paths"]:
            assert Path(path).read_bytes() == b"prepared-media"
            if role.role == "http":
                fd = os.open(path, os.O_WRONLY)
                os.close(fd)
        for path in probe["links"]:
            assert os.readlink(path)
        probes[role] = probe
    granted = [namespaces[role] for role in namespaces if inventory.specs[role].bindings.shared_directories]
    assert len(set(granted)) == len(granted), "Granted roles shared a user namespace"

    endpoint = next(e for e in inventory.resolution.endpoints if e.role == "relay")
    with closing(http.client.HTTPConnection(endpoint.address, endpoint.port, timeout=5)) as connection:
        connection.request("POST", "/shared-proc", body=json.dumps(probes[inventory.identity("http")]),
                           headers={"Content-Type": "application/json"})
        response = connection.getresponse()
        assert response.status == 200 and response.read(128) == b"proc-denied", "Reader bypassed writer sandbox via procfs"
    with host_account_helper(inventory, entry, cache, probes[inventory.identity("http")]) as pid:
        host_path = f"/proc/{pid}/root{cache}/frame.txt"
        assert Path(host_path).read_bytes() == b"prepared-media"
        fd = os.open(host_path, os.O_WRONLY)
        os.close(fd)
        with socket.socket(socket.AF_UNIX) as connection:
            connection.settimeout(5)
            connection.connect(inventory.resolution.unix_endpoints[0].path)
            connection.sendall(b"host" + json.dumps(pid).encode() + b"\n")
            assert connection.recv(32) == b"host-denied", "Ungranted role bypassed the host parent via a helper"
    with socket.socket(socket.AF_UNIX) as connection:
        connection.settimeout(5)
        connection.connect(inventory.resolution.unix_endpoints[0].path)
        connection.sendall(b"proc" + json.dumps(probes[inventory.identity("relay")]).encode())
        assert connection.recv(32) == b"proc-denied", "Unlisted role bypassed reader sandbox via procfs"
    for name, before in observed.items():
        after = release.service(host, inventory.units[name])
        assert (before["MainPID"], before["process"]["start"]) == (after["MainPID"], after["process"]["start"])
    assert Path(cache, "frame.txt").read_bytes() == b"prepared-media"


def peer_reachable(host, *, opened):
    for address in network.ADDRESSES:
        response = host.run(["ip", "netns", "exec", network.PEER, "python3", "-I", "-c", PEER_PROBE,
                             address, str(PORT), "yes" if opened else "no"], timeout=8, check=False)
        if opened:
            assert response.returncode == 0 and response.stdout == RELAY_BODY, "Peer did not receive the relay's bytes"
        else:
            assert response.returncode == 2 and not response.stdout, "Public TCP connection was not refused or timed out"


def public_observation(host, topology, profile, *, inventory=None, opened=False):
    placed = parse_profile(profile, topology)
    claims = listeners.public_claims(placed)
    observation = firewall.observe(host, placed.instance_id, claims, bindings=placed.listeners, opened=opened)
    assert observation.closed is not opened
    expected = {}
    if opened:
        backend = next(e for e in inventory.resolution.endpoints if (e.role, e.listener) == ("relay", "control"))
        assert ipaddress.ip_address(backend.address).is_loopback and backend.port != PORT
        expected = edge.stream_projection(placed, inventory.resolution, None, topology=topology)
        assert expected and all("proxy_pass " + backend.address + ":" + str(backend.port) + ";" in value for value in expected.values())
        expected["http-open.conf"] = '"" 1;\n'
    edge.observe_projection(host, placed.instance_id, ("http", "relay"), expected=expected)
    if opened:
        observed = tuple(s for s in listeners.observe_sockets(host) if any(listeners.conflicts(s.socket, claim.socket) for claim in claims))
        assert not listeners.ownership_findings(claims, observed,
            {"nginx": listeners.process_members(host, "nginx.service")}, edge_verified=True), "Public sockets must belong to nginx"
    peer_reachable(host, opened=opened)


def manager_fields(unit, *names):
    text = run(["systemctl", "show", "--all", "--no-pager", "--property=" + ",".join(names), unit]).stdout
    fields = dict(line.split("=", 1) for line in text.splitlines() if "=" in line)
    assert set(names) <= fields.keys(), f"Manager omitted requested properties of {unit}"
    return fields


def run_scheduled_diff_backup(host, project, profile):
    registry, entry = host.require_identity(project, profile)
    revision_before = registry["revision"]
    backup_before = entry.get("backup", {}).get("last_complete_id")
    unit = "foundry-backup-diff-cluster.service"
    started = time.monotonic()
    run(["systemctl", "start", unit], timeout=600)
    elapsed_seconds = time.monotonic() - started
    status = manager_fields(unit, "Result", "ActiveState")
    assert status["Result"] == "success" and status["ActiveState"] != "failed", status
    registry, entry = host.require_identity(project, profile)
    revision_after = registry["revision"]
    backup_after = entry.get("backup", {}).get("last_complete_id")
    assert revision_after > revision_before
    assert backup_after and backup_after != backup_before
    return elapsed_seconds, revision_before, revision_after


def assert_serving(host, entry, inventory):
    domain = entry["profile"]["domain"]
    import http.client
    import socket
    import ssl
    with socket.create_connection(("127.0.0.1", 443), timeout=8) as raw:
        with ssl.create_default_context().wrap_socket(raw, server_hostname=domain) as tls:
            tls.sendall(f"GET /health/ready HTTP/1.1\r\nHost: {domain}\r\nConnection: close\r\n\r\n".encode("ascii"))
            with http.client.HTTPResponse(tls) as response:
                response.begin()
                assert response.status == 200 and json.loads(response.read(1024)) == {"ready": True}, \
                    "Domain-routed HTTPS readiness failed"
    public_observation(host, inventory.topology, entry["profile"], inventory=inventory, opened=True)
    claims = listeners.private_claims(inventory.profile.instance_id, inventory.resolution, inventory.topology)
    sockets = listeners.observe_sockets(host)
    for claim in claims:
        if claim.role in ("http", "relay"):
            owned = listeners.process_members(host, inventory.units[claim.identity])
            assert any(listeners.matches(claim, sock.socket) and owned.intersection(sock.pids) for sock in sockets), \
                "Selected backend socket lost its workload owner"


def serving_snapshot(host, entry, inventory):
    import admission
    instance = inventory.profile.instance_id
    store = admission.AdmissionStore(host, instance)
    network_dir = host.paths.state / "network"
    routes = host.paths.p(edge.RUNTIME) / instance
    files = (store.durable / "selection.json", store.runtime / "boot.json", listeners.feature_site(host, entry),
             network_dir / instance / "withdrawal.json", network_dir / instance / "references.json",
             network_dir / "nginx-references.json", *routes.iterdir())
    assert (routes / "http-open.conf") in files and any(path.name.startswith("stream-") for path in files)
    state = {str(path): path.read_bytes() for path in files}
    for binary in ("iptables", "ip6tables"):
        state[binary] = run([binary, "-w", "5", "-S", firewall.chain_name(instance)]).stdout
    for unit in inventory.units.values():
        values = manager_fields(unit, "MainPID", "InvocationID")
        assert int(values["MainPID"]) > 0 and len(values["InvocationID"]) == 32
        state[unit] = values
    return state


def phase_identity(unit):
    return manager_fields(unit, "InvocationID", "ExecMainStartTimestampMonotonic", "ExecMainExitTimestampMonotonic")


def boot_refusal(invocation):
    import re
    assert re.fullmatch(r"[a-f0-9]{32}", invocation)
    run(["journalctl", "--sync"])
    lines = run(["journalctl", "--no-pager", "-o", "cat", "_SYSTEMD_INVOCATION_ID=" + invocation]).stdout.splitlines()
    return next((line for line in lines if re.fullmatch(r"feature_runtime_refused: boot: [a-z0-9_]+", line)), None)


def nginx_restart_while_serving(host, entry, inventory, *, coordinator_active):
    import feature_network
    boot, opener = services.admission_units(inventory.profile.instance_id)
    shared_unit = feature_network.BOOT_UNIT
    disk, loaded = services.unit_generations(host, entry)
    for unit in (boot, opener):
        graph = manager_fields(unit, "Wants", "Requires", "After", "PartOf", "UnitFileState")
        assert graph["UnitFileState"] == "enabled" and disk[unit] == loaded[unit]
        assert "nginx.service" not in (graph["Requires"] + " " + graph["PartOf"]).split()
        if unit == boot:
            assert all("nginx.service" in graph[key].split() for key in ("Wants", "After"))
        else:
            assert boot in graph["Requires"].split() and {boot, *inventory.units.values()} <= set(graph["After"].split())
    if not coordinator_active:
        # Model installing the nginx drop-in on an already serving host. Only this fixture setup
        # suppresses stop propagation. Both measured restarts use the normal manager transaction.
        run(["systemctl", "--job-mode=ignore-dependencies", "stop", shared_unit])
    expected = ("active", "exited") if coordinator_active else ("inactive", "dead")
    for unit in (shared_unit, boot):
        fields = manager_fields(unit, "ActiveState", "SubState")
        assert (fields["ActiveState"], fields["SubState"]) == expected, (unit, fields)
    assert_serving(host, entry, inventory)
    before = serving_snapshot(host, entry, inventory)
    phases = [phase_identity(unit) for unit in (boot, opener)]
    master = manager_fields("nginx.service", "MainPID", "InvocationID")
    run(["systemctl", "restart", "nginx.service"])
    assert manager_fields("nginx.service", "MainPID", "InvocationID") != master
    assert manager_fields(shared_unit, "SubState")["SubState"] == "exited"
    assert_serving(host, entry, inventory)
    assert before == serving_snapshot(host, entry, inventory), "nginx restart changed serving state"
    assert phases == [phase_identity(unit) for unit in (boot, opener)], "nginx restart invoked instance admission"
    if coordinator_active:
        workers = edge._worker_identities(host)
        assert run(["systemctl", "restart", boot], check=False).returncode != 0, "A live boot must refuse"
        attempted = phase_identity(boot)
        assert attempted["ExecMainStartTimestampMonotonic"] != phases[0]["ExecMainStartTimestampMonotonic"]
        assert attempted["InvocationID"] != phases[0]["InvocationID"]
        assert boot_refusal(attempted["InvocationID"]) == "feature_runtime_refused: boot: network_backend_alive"
        assert phase_identity(opener) == phases[1], "Direct boot restart invoked the opener"
        assert_serving(host, entry, inventory)
        assert before == serving_snapshot(host, entry, inventory), "Refused coordinator changed serving state"
        assert workers == edge._worker_identities(host), "Refused coordinator reloaded nginx"
    print("PASS nginx restart preserved feature traffic and state; coordinator initially " + expected[0], flush=True)


def cold_job_controls(host, entry, inventory, store, boot):
    """Real runnable and independently blocked start jobs must preserve the old closure."""
    unit = inventory.units[inventory.identity("relay")]
    fragment = Path(manager_fields(unit, "FragmentPath")["FragmentPath"])
    original = fragment.read_bytes()
    blocker = "foundry-acceptance-delay-" + uuid.uuid4().hex + ".service"
    barrier = Path("/run/systemd/system", blocker)
    service = "[Service]\nType=oneshot\nExecStart=/usr/bin/sleep 90\nSuccessExitStatus=SIGTERM\n"
    network_dir = host.paths.state / "network"
    files = (store.runtime / "boot.json", store.durable / "selection.json", listeners.feature_site(host, entry),
             network_dir / store.instance_id / "withdrawal.json", edge._reference_path(host, store.instance_id),
             network_dir / "nginx-references.json")
    def snapshot():
        return ({p: p.read_bytes() for p in files},
                {p: p.read_bytes() for p in (host.paths.p(edge.RUNTIME) / store.instance_id).iterdir()},
                [run([tool, "-w", "5", "-S", firewall.chain_name(store.instance_id)]).stdout
                 for tool in ("iptables", "ip6tables")], edge._worker_identities(host))
    run(["systemctl", "stop", boot])
    with barrier.open("x") as stream:
        stream.write(service)
    try:
        for state in ("running", "waiting"):
            ordering = "[Unit]\nRequires=" + blocker + "\nAfter=" + blocker + "\n" if state == "waiting" else ""
            fragment.write_text(ordering + service)
            run(["systemctl", "daemon-reload"])
            run(["systemctl", "reset-failed", unit])
            prior = manager_fields(unit, "ActiveState", "SubState", "After", "Job")
            assert prior["ActiveState"] == "inactive" and prior["Job"] in ("", "0"), prior
            if state == "waiting":
                assert blocker in prior["After"].split(), prior
            run(["systemctl", "start", "--no-block", unit])
            def observed():
                fields = manager_fields(unit, "Job", "After", "ActiveState", "MainPID", "ControlPID")
                rows = run(["systemctl", "list-jobs", "--full", "--no-pager", "--no-legend", unit]).stdout.splitlines()
                return fields if [fields["Job"], unit, "start", state] in [r.split() for r in rows] else None
            fields = wait_for(observed, "Missing negative-control " + state + " start", timeout=15)
            assert boot not in fields["After"].split(), fields
            if state == "waiting":
                assert blocker in fields["After"].split() and fields["ActiveState"] == "inactive", fields
                assert fields["MainPID"] == fields["ControlPID"] == "0", fields
            before = snapshot()
            prior_phase = phase_identity(boot)
            assert run(["systemctl", "start", boot], check=False).returncode != 0
            attempted = phase_identity(boot)
            assert attempted["ExecMainStartTimestampMonotonic"] != prior_phase["ExecMainStartTimestampMonotonic"]
            assert attempted["InvocationID"] != prior_phase["InvocationID"]
            assert manager_fields(unit, "Job")["Job"] == fields["Job"], "Negative control job disappeared"
            assert boot_refusal(attempted["InvocationID"]) == "feature_runtime_refused: boot: network_backend_alive"
            assert snapshot() == before, "Cold negative control changed protected state"
            print("PASS cold negative control", unit, fields["Job"], "start", state, flush=True)
            run(["systemctl", "stop", unit, blocker])
    finally:
        run(["systemctl", "stop", unit, blocker], check=False)
        fragment.write_bytes(original)
        run(["systemctl", "reset-failed", boot], check=False)
        barrier.unlink()
        run(["systemctl", "daemon-reload"])


def cold_transaction(host, entry, inventory, *, held=None, while_opener_paused=None):
    import admission
    import feature_lifecycle
    import feature_network
    import shared_directories
    from contracts import ClosureEvidence, ClosureStage, atomic_json
    instance = inventory.profile.instance_id
    store = admission.AdmissionStore(host, instance)
    boot, opener = services.admission_units(instance)
    enabled = [inventory.units[name] for name in services.enabled_units(host, inventory.units)]
    assert set(enabled) == set(inventory.units.values())
    feature_lifecycle.stop_units(host, inventory)
    run(["systemctl", "restart", boot])
    if held:
        from feature_maintenance import marker_path
        marker = host.paths.p(marker_path(held))
        marker_bytes = marker.read_bytes()
    prior_closure = admission.read_owned(host, store.runtime / "boot.json", ClosureEvidence.parse)
    run(["systemctl", "stop", opener, boot, feature_network.BOOT_UNIT])
    public_chains = listeners.public_claims(inventory.profile)
    assert firewall.observe(host, instance, public_chains, bindings=inventory.profile.listeners).closed
    shared_directories.discard(host, inventory.topology, instance, entry["allocations"]["uid"], entry["allocations"]["gid"])
    # Only this instance is registered on the disposable host. Retire its /run trees after unmounting.
    # Reset boot-scoped network evidence while keeping the durable selection, journals and unit files.
    assert set(host.read_registry()["instances"]) == {instance}
    import tempfile
    previous = Path(tempfile.mkdtemp(prefix="foundry-acceptance-cold-", dir="/run"))
    for index, path in enumerate((store.runtime, host.paths.p(admission.RUNTIME_PINS) / instance,
                 host.paths.p("/run/foundry/services") / instance, host.paths.p(edge.RUNTIME) / instance)):
        if path.exists():
            path.rename(previous / str(index))
    previous_boot = str(uuid.uuid4())
    for path in (host.paths.state / "network" / instance / "withdrawal.json", edge._reference_path(host, instance),
                 host.paths.state / "network/nginx-references.json"):
        atomic_json(path, {**read_json(path), "boot_id": previous_boot}, mode=0o600)
    assert not (store.runtime / "boot.json").exists()
    target = "foundry-acceptance-" + uuid.uuid4().hex + ".target"
    path = Path("/run/systemd/system", target)
    with path.open("x") as stream:
        stream.write("[Unit]\nDescription=Feature cold boot acceptance\nRequires=" + " ".join((boot, *enabled, opener)) + "\n")
    with ExitStack() as cleanup:
        cleanup.callback(run, ["systemctl", "daemon-reload"])
        cleanup.callback(path.unlink)
        if while_opener_paused is not None:
            cleanup.enter_context(sampled_opener_override(host, opener))
        run(["systemctl", "daemon-reload"])
        prior_open = phase_identity(opener)["ExecMainStartTimestampMonotonic"]
        print("COLD manager:", run(["systemctl", "--version"]).stdout.splitlines()[0], flush=True)
        with host.lock("host"):
            run(["systemctl", "start", "--no-block", target])
            def boot_started():
                fields = manager_fields(boot, "ActiveState", "MainPID", "ControlPID", "InvocationID", "Job", "Before")
                return fields if fields["ActiveState"] == "activating" and max(int(fields[p]) for p in ("MainPID", "ControlPID")) else None
            phase = wait_for(boot_started, "Coordinator never started in the cold transaction", timeout=45)
            jobs = run(["systemctl", "list-jobs", "--full", "--no-pager", "--no-legend"]).stdout.splitlines()
            typed = [row for row in services._manager_jobs(host) if row[1] in {boot, *enabled}]
            print("COLD manager ListJobs:", json.dumps(typed), flush=True)
            observations = {}
            for unit in enabled:
                fields = manager_fields(unit, "Job", "ActiveState", "After", "ControlGroup", "MainPID", "ControlPID")
                fields["after_coordinator"] = boot in fields.pop("After").split()
                fields["job_rows"] = [line.split() for line in jobs if line.split()[1:2] == [unit]]
                group = fields["ControlGroup"]
                fields["cgroup_pids"] = sorted({pid for proc in (Path("/sys/fs/cgroup" + group).rglob("cgroup.procs") if group else ())
                                               for pid in proc.read_text().split()})
                observations[unit] = fields
            print("COLD coordinator while held:", phase, flush=True)
            print("COLD workload jobs while coordinator held:", json.dumps(observations, sort_keys=True), flush=True)
        if while_opener_paused is not None:
            with wait_for_sampled_opener(opener):
                while_opener_paused()
        wait_for(lambda: manager_fields(target, "Job")["Job"] in ("", "0"), "Cold transaction did not settle", timeout=180)
        result = manager_fields(boot, "Result", "ActiveState", "SubState")
        refusal = boot_refusal(phase["InvocationID"])
        closure_path = store.runtime / "boot.json"
        outcomes = {unit: manager_fields(unit, "ActiveState", "InvocationID") for unit in enabled}
        print("COLD transaction outcome:", json.dumps({"coordinator": result, "refusal": refusal,
              "closure": closure_path.is_file(), "workloads": outcomes, "opener": manager_fields(opener, "Result")}),
              flush=True)
        assert all(row["Job"].isdecimal() and int(row["Job"]) > 0 and
                   row["job_rows"] == [[row["Job"], unit, "start", "waiting"]] and row["after_coordinator"]
                   and unit in phase["Before"].split() and row["ActiveState"] == "inactive" and row["MainPID"] == row["ControlPID"] == "0"
                   and not row["cgroup_pids"] for unit, row in observations.items()), "Incomplete cold start job evidence"
        assert result["SubState"] == "exited" and result["Result"] == "success" and not refusal, "Cold coordinator failed"
        assert manager_fields(target, "ActiveState")["ActiveState"] == "active"
        assert manager_fields(opener, "Result")["Result"] == "success"
        assert int(phase_identity(opener)["ExecMainStartTimestampMonotonic"]) > int(prior_open or "0")
        closure = admission.read_owned(host, closure_path, ClosureEvidence.parse)
        assert closure.id != prior_closure.id and closure.operation_id == prior_closure.operation_id
        assert closure.stage is ClosureStage.APPLICATION_CLOSED and closure.boot_id == admission.boot_id(host)
        assert closure.candidate_resolution_id == inventory.resolution.id and set(closure.units) == set(inventory.units)
        for identity, unit in inventory.units.items():
            if identity == held:
                condition = manager_fields(unit, "ConditionResult", "ActiveState", "MainPID")
                assert condition == {"ConditionResult": "no", "ActiveState": "inactive", "MainPID": "0"}, condition
                assert not list((store.runtime / "admitted" / identity.record_key).glob("*.json"))
                assert marker.read_bytes() == marker_bytes
                continue
            assert outcomes[unit]["ActiveState"] == "active", outcomes[unit]
            receipt = store.runtime / "admitted" / identity.record_key / (outcomes[unit]["InvocationID"] + ".json")
            assert admission.read_owned(host, receipt, lambda value: value)["unit"] == asdict(identity)
        assert_serving(host, entry, inventory)
        if held:
            print("PASS mixed-maintenance cold transaction preserved hold", held.record_key,
                  "and admitted the continuing copies with public ingress", flush=True)
        else:
            print("PASS cold transaction published closure, admitted every enabled copy and opened public ingress", flush=True)


@contextmanager
def single_copy_hold(host, entry, inventory, held):
    """Seed the persistent single-copy hold on this disposable fixture without pausing the application."""
    import admission
    import feature_maintenance
    from contracts import record_document
    store = admission.AdmissionStore(host, held.instance_id)
    marker = host.paths.p(feature_maintenance.marker_path(held))
    def publish(selection):
        store._write(store.durable / "selection.json", selection)
        registry = host.read_registry()
        entry["deployment_selection"] = record_document(selection)
        host.journal(registry, entry)
    with host.lock("host"), host.lock(held.instance_id), store._lock():
        original, _ = store._selection()
        assert not original.maintenance_holds and not marker.exists()
        feature_maintenance.publish_markers(host, inventory, {held})
        publish(replace(original, maintenance_holds=(held.record_key,)))
    try:
        yield
    finally:
        with host.lock("host"), host.lock(held.instance_id), store._lock():
            publish(original)
            marker.unlink()


def assert_listener_report(result, entry):
    instances = [instance for project in result["projects"] for instance in project["instances"]]
    instance = next(instance for instance in instances if instance["name"] == entry["name"])
    value = instance["network"]
    rows = [row for row in value["listeners"] if row["port"] == PORT]
    assert len(rows) == 2 and {row["address"] for row in rows} == set(network.ADDRESSES)
    assert all((row["role"], row["listener"], row["expected_owner"], row["tls"], row["authentication"]) ==
               ("relay", "control", "nginx", "none", True) for row in rows)
    confinement, = [r for r in value["confinement"] if r["role"] == "wildcard"]
    assert confinement["state"] == "verified" and all(confinement["proof"]["programs"])
    private, = [r for r in value["private_listeners"] if r["role"] == "wildcard"]
    assert private["visibility"] == "private" and private["wildcard"] and private["confinement"] == "loopback"
    assert not any(r["port"] == private["port"] for r in value["unexpected_exposure"])
    assert private["port"] not in result["host"]["network"]["public_listeners"]
    assert not any(f["code"] in {"network_confinement_unverified", "listener_owner_unverified", "nginx_projection_unverified", "declared_listener_absent"}
                   for f in value["findings"])


def assert_public_listener_binding(inventory, profile):
    public, = inventory.specs[inventory.identity("http")].bindings.public_listeners
    assert (public.name, public.role, public.listener, public.hostname, public.port, public.tls, public.transport,
            public.public_addresses) == ("relay_public", "relay", "control", "relay." + profile["domain"],
                                         PORT, "none", "tcp", tuple(network.ADDRESSES))


def assert_secret_template(host, inventory, entry, secret):
    paths = services.ServicePaths.for_unit(inventory.specs[inventory.identity("relay")].identity, inventory.resolution.id, inventory.roles["relay"])
    config = Path(paths.config("private", "rendered-template", "relay.yaml"))
    account = pwd.getpwnam(entry["name"])
    assert config.is_file(), "Prepared secret template is missing"
    assert (config.stat().st_uid, config.stat().st_gid, config.stat().st_mode & 0o777) == (0, account.pw_gid, 0o640)
    assert json.loads(config.read_text().removeprefix("token: ")) == secret, "Prepared template differs from private input"
    baseline = Path(paths.base) / "current/baselines/private"
    assert baseline.read_bytes() == config.read_bytes()
    assert (baseline.stat().st_uid, baseline.stat().st_gid, baseline.stat().st_mode & 0o777) == (0, account.pw_gid, 0o640)
    assert run(["runuser", "-u", entry["name"], "--", "test", "-r", str(config)], check=False).returncode == 0
    home = Path(paths.base) / "current/config/fixture-home"
    tree = home / ".config/fixture"
    assert services.config_environment(inventory.roles["relay"], paths)["HOME"] == str(home)
    assert json.loads((tree / "global.json").read_text()) == {"token": secret}
    assert (tree / "profiles/stream/basic.ini").read_text() == "[Output]\nMode=Advanced\n"
    assert json.loads((tree / "profiles/stream/streamEncoder.json").read_text()) == {"keyint_sec": 1}
    for path in tree.rglob("*"):
        assert not path.is_symlink()
        assert path.stat().st_uid == account.pw_uid
        assert path.stat().st_mode & 0o777 == (0o700 if path.is_dir() else 0o600)
    assert run(["runuser", "-u", entry["name"], "--", "test", "-w", str(tree / "global.json")], check=False).returncode == 0
    relay_unit = inventory.units[inventory.identity("relay")]
    assert "HOME=" + str(home) in run(["systemctl", "cat", relay_unit]).stdout
    for pid in listeners.process_members(host, relay_unit):
        assert ("HOME=" + str(home)).encode() in Path(f"/proc/{pid}/environ").read_bytes().split(b"\0")
    # Check every workload process, not merely MainPID, without printing bytes.
    for unit in inventory.units.values():
        members = listeners.process_members(host, unit)
        assert members, "Workload cgroup has no processes"
        for pid in members:
            for leaf in ("cmdline", "environ"):
                assert secret.encode() not in Path(f"/proc/{pid}/{leaf}").read_bytes(), "Secret leaked into a process interface"
        assert secret not in run(["systemctl", "cat", unit]).stdout, "Secret leaked into a unit"
    journal = run(["journalctl", "--boot", "--no-pager", "--output=cat"], timeout=30).stdout
    assert secret not in journal and json.dumps(secret)[1:-1] not in journal, "Secret leaked into the journal"
    assert secret not in json.dumps(host.read_registry()), "Secret leaked into public state"
    return config.resolve()


def assert_shared_files(host, inventory, entry, report):
    import http.client
    import backup
    binding, = inventory.specs[inventory.identity("relay")].bindings.shared_directories
    assert binding.access == "read-only" and binding.max_bytes == 1048576
    assert inventory.specs[inventory.identity("http")].bindings.shared_directories[0].access == "read-write"
    assert not inventory.specs[inventory.identity("socket-provider")].bindings.shared_directories
    assert Path(binding.path, "frame.txt").read_bytes() == b"prepared-media"
    import socket
    with socket.socket(socket.AF_UNIX) as connection:
        connection.settimeout(5)
        connection.connect(inventory.resolution.unix_endpoints[0].path)
        connection.sendall(b"deny")
        assert connection.recv(32) == b"denied", "Unlisted running role could access the writer's existing file"
    endpoint = next(e for e in inventory.resolution.endpoints if e.role == "relay")
    connection = http.client.HTTPConnection(endpoint.address, endpoint.port, timeout=5)
    try:
        connection.request("GET", "/shared")
        response = connection.getresponse()
        assert response.status == 200 and response.read(128) == b"shared-read-only;writer-enospc"
    finally:
        connection.close()
    assert_procfs_isolation(host, inventory, entry, binding.path)
    # The evidence comes from the real reader process in its unit, not runuser
    # outside the sandbox (all roles deliberately share the same UID).
    info = Path(binding.path).lstat()
    import stat
    parent = Path(binding.path).parent.lstat()
    assert stat.S_ISDIR(parent.st_mode) and stat.S_IMODE(parent.st_mode) == 0o700
    assert (parent.st_uid, parent.st_gid) == (0, 0)
    assert stat.S_IMODE(info.st_mode) == 0o700
    assert (info.st_uid, info.st_gid) == (entry["allocations"]["uid"], entry["allocations"]["gid"])
    capacity = __import__("os").statvfs(binding.path)
    assert capacity.f_blocks * capacity.f_frsize == binding.max_bytes
    coverage = backup.service_coverage(inventory)
    cache = next(item for item in coverage["shared_directories"] if item["name"] == "render-cache")
    assert cache["state"] == "disposable" and not cache["backed_up"] and not cache["restored"]
    assert "shared_directories" not in coverage["supported_components"]
    # Inspect the real encrypted-configuration input archive before encryption.
    files, _ = backup._archive_files(host, entry)
    assert not any("render-cache" in name or "/shared/" in name for name in files)
    assert not any(Path(binding.path) == path or Path(binding.path) in path.parents for path in files.values())
    instances = [instance for project in report["projects"] for instance in project["instances"]]
    instance = next(instance for instance in instances if instance["name"] == entry["name"])
    cache = next(item for item in instance["shared_directories"] if item["name"] == "render-cache")
    assert cache["status"] == "verified" and cache["bound"] == "tmpfs"
    assert cache["state"] == "disposable" and not cache["backed_up"] and not cache["restored"]


def assert_unix_binding(host, inventory, entry):
    import stat
    import time
    endpoint = inventory.specs[inventory.identity("relay")].bindings.endpoints[0].endpoint
    info = Path(endpoint.directory).lstat()
    assert stat.S_ISDIR(info.st_mode) and stat.S_IMODE(info.st_mode) == 0o700
    assert (info.st_uid, info.st_gid) == (entry["allocations"]["uid"], entry["allocations"]["gid"])
    assert stat.S_ISSOCK(Path(endpoint.path).lstat().st_mode)
    assert services.wait_ready(host, inventory, inventory.identity("socket-provider"), time.monotonic() + 15)
    # Run as the consumer account using its delivered descriptor, not a guessed path.
    from runtime_config import write_binding_descriptor
    descriptor = write_binding_descriptor(host, entry, inventory.deployment, inventory.resolution, inventory.specs[inventory.identity("relay")])
    probe = ("import json,socket,sys; d=json.load(open(sys.argv[1])); "
             "b=next(b for b in d['bindings']['endpoints'] if b['name']=='socket'); "
             "s=socket.socket(socket.AF_UNIX); s.settimeout(3); s.connect(b['endpoint']['path']); "
             "s.sendall(b'ping'); assert s.recv(32)==b'unix-ready'")
    host.run(["runuser", "-u", entry["name"], "--", "python3", "-I", "-c", probe, str(descriptor)])
    for role in inventory.select(roles=["relay", "socket-provider"]):
        unit = run(["systemctl", "cat", inventory.units[role]]).stdout
        assert endpoint.directory in next(line for line in unit.splitlines() if line.startswith("ReadWritePaths="))
        assert "PrivateTmp=yes" in unit and "ProtectSystem=strict" in unit
    return endpoint


def feature_archive(source, destination, host_id, *, confined=False, copies=0, version=None,
                    extra_files=None, pending_secret=False, external_listeners=None, separate_account=False):
    with tarfile.open(source, "r:gz") as incoming:
        files = {item.name: incoming.extractfile(item).read() for item in incoming if item.isfile()}
    manifest = json.loads(files.pop("manifest.json"))
    if version is not None:
        prefix = "private-source-maps/" + manifest["version"] + "/"
        files = {"private-source-maps/" + version + "/" + name[len(prefix):] if name.startswith(prefix) else name: data
                 for name, data in files.items()}
        manifest["version"] = version
    project = {"schema": 1, "id": manifest["project_id"], "slug": manifest["instance"].removesuffix("-" + manifest["environment"])}
    profile = read_json(Path("/verification/foundry-go/tests/fixtures/deploy-acceptance/deploy/environments/acceptance.json"))
    profile.update(schema=3, architecture=manifest["architecture"], instance_id=manifest["instance_id"],
                   placement={"http": 1, "relay": 1, "socket-provider": 1}, listeners={})
    # Synthetic certificates are issued only for the disposable acceptance zone.
    profile["domain"] = f"{project['slug']}-{profile['environment']}.acceptance.invalid"
    profile["host"]["host_id"] = host_id
    profile["listeners"] = {"relay.control": {"ports": [PORT],
        "source_cidrs": [network.PEER_ADDRESSES[0] + "/32", network.PEER_ADDRESSES[1] + "/128"],
        "dns": {"mode": "external", "hostname": "relay." + profile["domain"],
                "public_addresses": list(network.ADDRESSES), "proxied": False}}}
    if external_listeners:
        profile["external_listeners"] = external_listeners
    checksum = hashlib.sha256(files["artisan"]).hexdigest()
    platform = "linux-" + profile["architecture"]
    # Containers mount the framework at /verification/foundry-go; unit tests run from the repository.
    fixture = next(root for root in (Path("/verification/foundry-go/tests/fixtures/deploy-acceptance"),
                                     Path(__file__).resolve().parents[3] / "tests/fixtures/deploy-acceptance")
                   if (root / "deploy/rehearsal/topology.json").is_file())
    tree_configs = json.loads((fixture / "deploy/rehearsal/topology.json").read_text())["roles"][1]["configs"]
    topology = parse_topology({"schema": 2, "shared_directories": {
        "render-cache": {"state": "disposable", "max_bytes": 1048576, "writers": ["http"], "readers": ["relay"]}}, "roles": [
        {"name": "http", "kind": "builtin", "requires": ["relay"], "packages": ["jq"],
         "bindings": {"relay": {"endpoint": {"role": "relay", "listener": "control", "scheme": "http"}},
                      "relay_public": {"public_listener": {"role": "relay", "listener": "control"}},
                      "checksum": {"executable": {"package": "jq", "path": "/usr/bin/jq"}}}},
        {"name": "relay", "kind": "executable", "executable": {"artifact": "relay", "entry": "server"},
         "arguments": [{"literal": "feature:relay"}, {"listener_address": "control"}, {"listener_port": "control"},
                       {"binding_socket_path": "socket"}, {"shared_directory_path": "render-cache"}],
         "requires": ["socket-provider"],
         "bindings": {"socket": {"endpoint": {"role": "socket-provider", "listener": "control", "scheme": "unix"}}},
         "environment": {"XDG_RUNTIME_DIR": {"binding_socket_directory": "socket"},
                         "WAYLAND_DISPLAY": {"binding_socket_name": "socket"},
                         "RENDER_CACHE": {"shared_directory_path": "render-cache"}},
         "secret_files": {"TOKEN_FILE": "relay-template-token"},
         "configs": {**tree_configs, "private": {"source": "deploy/files/relay.yaml", "mode": "rendered-template",
                                 "format": "yaml", "path": "relay.yaml", "directory_environment": "XDG_CONFIG_HOME"}},
         "listeners": {"control": {"transport": "tcp", "bind": "public", "tls": "none", "authentication": True}},
         "readiness": {"kind": "http", "listener": "control", "path": "/ready", "status": 200, "body": "feature-relay-ready"},
         "restart": {"policy": "on-failure", "delay_seconds": 5, "burst": 5},
         "limits": {"memory_bytes": 268435456, "cpu_percent": 100, "tasks": 64},
         "maintenance": "continue", "state": {"kind": "disposable"}},
        {"name": "socket-provider", "kind": "executable",
         "executable": {"artifact": "relay", "entry": "server"},
         "arguments": [{"literal": "feature:unix"}, {"listener_socket_path": "control"}],
         "environment": {"XDG_RUNTIME_DIR": {"listener_socket_directory": "control"}},
         "listeners": {"control": {"transport": "unix", "socket": "fixture.sock"}},
         "readiness": {"kind": "unix", "listener": "control", "timeout_seconds": 15},
         "restart": {"policy": "on-failure", "delay_seconds": 5, "burst": 5},
         "limits": {"memory_bytes": 67108864, "cpu_percent": 100, "tasks": 16},
         "maintenance": "continue", "state": {"kind": "disposable"}}],
        "secrets": {"relay-template-token": {"prompt": "Relay template token"}},
        "artifacts": {"relay": {"version": "fixture-1", "format": "file", "executables": {"server": "relay"},
            "platforms": {platform: {"url": "https://acceptance.invalid/relay", "sha256": checksum}}}}})
    if confined:
        python = f"python{sys.version_info.major}.{sys.version_info.minor}"
        profile["placement"]["wildcard"] = 1
        raw = topology.projection()
        raw["roles"][0]["requires"].append("wildcard")
        raw["roles"].append({
            "name": "wildcard", "kind": "executable", "packages": [python, python + "-minimal"],
            "executable": {"package": python + "-minimal", "path": "/usr/bin/" + python},
            "network": {"confinement": "loopback"},
            "arguments": [{"literal": "-I"}, {"literal": "-c"}, {"literal":
                "import socket,sys; s=socket.create_server(('::',int(sys.argv[1])),family=socket.AF_INET6,dualstack_ipv6=True); "
                "exec('while True:\\n c,a=s.accept(); c.close()')"}, {"listener_port": "control"}],
            "listeners": {"control": {"transport": "tcp", "bind": "loopback", "wildcard": True}},
            "readiness": {"kind": "tcp", "listener": "control", "timeout_seconds": 15},
            "restart": {"policy": "on-failure", "delay_seconds": 5, "burst": 5},
            "limits": {"memory_bytes": 67108864, "cpu_percent": 100, "tasks": 16},
            "maintenance": "continue", "state": {"kind": "disposable"}})
        if separate_account:
            accounts.declare(raw["roles"][-1])
        topology = parse_topology(raw)
        invalid = copy.deepcopy(raw)
        invalid["roles"][-1].pop("network")
        try:
            parse_topology(invalid)
        except DeployError as error:
            assert error.code == "invalid_topology" and "confinement" in error.detail
        else:
            raise AssertionError("Unconfined wildcard declaration was accepted")
    if copies:
        python = f"python{sys.version_info.major}.{sys.version_info.minor}"
        profile["placement"][COPIES_ROLE] = copies
        raw = topology.projection()
        raw["shared_directories"]["render-cache"]["readers"].append(COPIES_ROLE)
        raw["secrets"]["copy-token"] = {"scope": "copy", "prompt": "Copy token"}
        raw["roles"][0]["bindings"]["copies"] = {"copies": {"role": COPIES_ROLE,
            "listener": "control", "scheme": "http", "secret": "copy-token"}}
        raw["roles"].append({
            "name": COPIES_ROLE, "kind": "executable",
            "secret_files": {"COPY_TOKEN_FILE": {"secret": "copy-token", "scope": "copy"}}, "packages": [python, python + "-minimal"],
            "executable": {"package": python + "-minimal", "path": "/usr/bin/" + python},
            "network": {"confinement": "loopback"},
            "requires": ["socket-provider"],
            "bindings": {"socket": {"endpoint": {"role": "socket-provider", "listener": "control", "scheme": "unix"}}},
            "arguments": [{"literal": "-I"}, {"literal": "-c"}, {"literal": "exec(" + repr(COPIES_PROGRAM) + ")"},
                          {"listener_port": "control"}, {"listener_socket_path": "control-unix"},
                          {"shared_directory_path": "render-cache"}, {"state_path": "probe"},
                          {"binding_socket_path": "socket"}, {"copy_number": "self"}],
            "listeners": {"control": {"transport": "tcp", "bind": "loopback", "wildcard": True},
                          "control-unix": {"transport": "unix", "socket": "copies.sock"}},
            "readiness": {"kind": "http", "listener": "control", "path": "/ready", "status": 200, "timeout_seconds": 15},
            "restart": {"policy": "on-failure", "delay_seconds": 5, "burst": 5},
            "limits": {"memory_bytes": 67108864, "cpu_percent": 100, "tasks": 16},
            "maintenance": "stop", "state": {"kind": "local-unprotected", "acknowledged": True}})
        topology = parse_topology(raw)
    if pending_secret:
        raw = topology.projection()
        raw["secrets"]["retention-pending"] = {"prompt": "Retention fixture secret"}
        raw["roles"][1]["secret_files"]["PENDING_FILE"] = "retention-pending"
        topology = parse_topology(raw)
    profile = parse_profile(profile, topology).projection()
    files.update(extra_files or {})
    payload_path = "deploy/artifacts/relay/" + checksum + ".bin"
    files[payload_path] = files["artisan"]
    files["deploy/files/relay.yaml"] = b"token: {{secret.TOKEN_FILE}}\n"
    for config in tree_configs.values():
        for file in config["files"].values():
            files[file["source"]] = (fixture / file["source"]).read_bytes()
    payload = destination.parent / "relay-fixture.bin"
    payload.write_bytes(files["artisan"])
    members = artifacts.inspect_payload(dict(topology.artifacts)["relay"], platform, payload, artifacts.ExpansionBudget())
    payload.unlink()
    kinds = artifacts.declared_release_files(topology, (), (payload_path,))
    declaration = ReleaseDeclaration.parse({"schema": 2, "topology": topology.projection(), "profile": profile,
        "topology_sha256": topology.sha256, "application_executables": {},
        "inventory": [{"path": name, "sha256": hashlib.sha256(data).hexdigest(), "size": len(data),
                       "kind": artifacts.release_member_kind(name, kinds)} for name, data in sorted(files.items())],
        "artifacts": [{"artifact": "relay", "platform": platform, "path": payload_path, "sha256": checksum,
                       "members": [asdict(member) for member in members]}]})
    manifest.update(schema=2, deployment=declaration.projection(), topology_sha256=topology.sha256,
                    files={name: hashlib.sha256(data).hexdigest() for name, data in files.items()})
    files["manifest.json"] = json.dumps(manifest).encode()
    with tarfile.open(destination, "w:gz", compresslevel=1) as outgoing:
        for name, data in sorted(files.items()):
            item = tarfile.TarInfo(name)
            item.size, item.mode = len(data), 0o755 if name == "artisan" else 0o644
            outgoing.addfile(item, io.BytesIO(data))
    disks = copy.deepcopy(tomllib.loads(files["config/deploy.toml"].decode())["app"]["services"]["storage"]["disks"])
    return project, profile, topology, disks


def assert_confined_wildcard(host, inventory):
    import time
    endpoint = next(e for e in inventory.resolution.endpoints if e.role == "wildcard")
    assert services.wait_ready(host, inventory, inventory.identity("wildcard"), time.monotonic() + 15)
    proof = network_confinement.isolation(host, inventory, inventory.identity("wildcard"))
    assert len(proof["programs"]) == 2 and all(proof["programs"])
    owners = listeners.process_members(host, inventory.units[inventory.identity("wildcard")])
    sockets = [s for s in listeners.observe_sockets(host) if s.socket.port == endpoint.port]
    assert sockets and all(ipaddress.ip_address(s.socket.address).is_unspecified and s.pids
                           and set(s.pids) <= owners for s in sockets)
    # Explicit accepts remove default-deny firewall as an explanation for isolation.
    with ExitStack() as cleanup:
        for tool in ("iptables", "ip6tables"):
            for chain in ("INPUT", "OUTPUT"):
                for direction in ("--dport", "--sport"):
                    rule = [chain, "-p", "tcp", direction, str(endpoint.port), "-j", "ACCEPT"]
                    host.run([tool, "-I", *rule])
                    cleanup.callback(host.run, [tool, "-D", *rule])
        for prefix in ([], ["ip", "netns", "exec", network.PEER]):
            for address in network.ADDRESSES:
                result = host.run([*prefix, "python3", "-I", "-c", PEER_PROBE, address, str(endpoint.port), "no"],
                                  check=False, timeout=8)
                assert result.returncode == 2 and not result.stdout, "Confined port reachable on a non-loopback address"
    assert not any(c.socket.port == endpoint.port for c in listeners.public_claims(inventory.profile))
    assert not any(r.port == endpoint.port for r in edge.upstream_references(host))
    return endpoint


def assert_numbered_copies(host, inventory, entry, count):
    """Inspect each real copy after activation has started HTTP and written its frame."""
    import http.client
    import socket
    import time
    import release
    import unix_sockets
    from contracts import copy_socket_name
    selected = inventory.copies(COPIES_ROLE)
    assert tuple(identity.ordinal for identity in selected) == tuple(range(1, count + 1))
    assert services.wait_ready_set(host, inventory, selected, time.monotonic() + 30)
    claims = listeners.private_claims(inventory.profile.instance_id, inventory.resolution, inventory.topology)
    observed = listeners.observe_sockets(host)
    snapshot = {}
    for identity in selected:
        unit, spec = inventory.units[identity], inventory.specs[identity]
        tcp, = [e for e in inventory.resolution.endpoints if (e.role, e.ordinal) == (identity.role, identity.ordinal)]
        unix, = [e for e in inventory.resolution.unix_endpoints if (e.role, e.ordinal) == (identity.role, identity.ordinal)]
        assert unix.name == copy_socket_name("copies.sock", identity.ordinal)
        assert unit.endswith(f"-{COPIES_ROLE}@{identity.ordinal}.service")
        assert spec.arguments[-1] == str(identity.ordinal)
        live = release.service(host, unit)
        assert live["ActiveState"] == "active" and live["NRestarts"] == "0" and live["process"]
        members = listeners.process_members(host, unit)
        sockets = [row for row in observed if row.socket.port == tcp.port]
        assert sockets and all(ipaddress.ip_address(row.socket.address).is_unspecified and row.pids
                               and set(row.pids) <= members for row in sockets)
        claim, = [claim for claim in claims if claim.identity == identity]
        assert claim.wildcard and not listeners.ownership_findings((claim,), sockets, {identity: members})
        proof = network_confinement.isolation(host, inventory, identity)
        assert len(proof["programs"]) == 2 and all(proof["programs"])
        assert unix_sockets.ready(host, unix, entry["allocations"]["uid"], entry["allocations"]["gid"],
                                  unit, time.monotonic() + 5)
        with socket.socket(socket.AF_UNIX) as connection:
            connection.settimeout(3)
            connection.connect(unix.path)
            assert connection.recv(32) == str(identity.ordinal).encode()
        with closing(http.client.HTTPConnection(tcp.address, tcp.port, timeout=3)) as connection:
            connection.request("GET", "/frame")
            response = connection.getresponse()
            assert response.status == 200
            delivered = json.loads(response.read(4096))
        paths = services.ServicePaths.for_unit(identity, inventory.resolution.id, inventory.roles[identity.role])
        state = Path(paths.state) / "data/probe"
        assert delivered == {"ordinal": identity.ordinal, "pid": int(live["MainPID"]), "state": str(state),
                             "unix": unix.path, "shared_read_only": True, "provider_ready": True, "frame_ready": True}
        provider, = spec.bindings.endpoints
        assert provider.name == "socket" and provider.endpoint.role == "socket-provider"
        grant, = spec.bindings.shared_directories
        assert grant.name == "render-cache" and grant.access == "read-only"
        marker = state / "identity.json"
        assert json.loads(marker.read_text())["ordinal"] == identity.ordinal
        snapshot[identity] = {"unit": unit, "pid": live["MainPID"], "start": live["process"]["start"],
                              "port": tcp.port, "socket": unix.path, "socket_inode": Path(unix.path).stat().st_ino,
                              "state": str(state), "marker": marker.read_bytes()}
    assert len({item["port"] for item in snapshot.values()}) == count
    assert len({item["socket"] for item in snapshot.values()}) == count
    assert len({item["state"] for item in snapshot.values()}) == count
    assert not inventory.specs[inventory.identity("socket-provider")].bindings.shared_directories
    return snapshot


def check_copy_consumers(host, entry, inventory, *, previous_paths=None):
    return acceptance_copies_consumers.check(host, entry, inventory,
        consumer=inventory.identity("http"), binding_name="copies", producer=COPIES_ROLE,
        secret_variable="COPY_TOKEN_FILE", previous_paths=previous_paths, check_console=True)


def assert_bounded_start_records(host, project, profile, inventory):
    """Start records clean up after themselves: 66 real starts of one unit, past the 64 bound, stay admitted and bounded."""
    import re
    import time
    import admission
    import contracts
    identity = inventory.identity("relay")
    unit = inventory.units[identity]
    store = admission.AdmissionStore(host, profile["instance_id"])
    admitted = store.runtime / "admitted" / identity.record_key
    base = Path(services.runtime_base(identity, inventory.resolution.id))

    def restart():
        # reset-failed clears the start rate limit the fast restarts would otherwise meet; restart returns after the start hooks.
        run(["systemctl", "reset-failed", unit], check=False)
        run(["systemctl", "restart", unit])
        assert run(["systemctl", "is-active", unit]).stdout.strip() == "active"

    def settle():
        assert services.wait_ready(host, inventory, identity, time.monotonic() + 90)

    def receipts():
        return sorted(path.name for path in admitted.iterdir() if re.fullmatch(r"[a-f0-9]{32}\.json", path.name))

    for _ in range(admission.MAX_ADMITTED_INVOCATIONS + 2):
        restart()
    settle()
    assert services.wait_ready(host, inventory, inventory.identity("http"), time.monotonic() + 90)
    current = run(["systemctl", "show", unit, "-p", "InvocationID", "--value"]).stdout.strip()
    assert current + ".json" in receipts(), "The running start is not admitted"
    assert len(receipts()) <= 2, receipts()
    assert len([path for path in (base / "invocations").iterdir() if re.fullmatch(r"[a-f0-9]{32}", path.name)]) <= 2
    use = json.loads(run([LAUNCHER, "status"], input=json.dumps(request(project, profile))).stdout)["admission_use"]["units"][identity.record_key]
    assert use["receipts"]["used"] <= 2 and use["receipts"]["bound"] == admission.MAX_ADMITTED_INVOCATIONS, use
    # Supplement, not a substitute for the real loop above: one restart reaps well-formed dead receipts at once.
    live = contracts.read_json(admitted / (current + ".json"))
    seeded = []
    for number in range(admission.MAX_ADMITTED_INVOCATIONS - 1):
        ident = format(0xacc000 + number, "032x")
        dead = {**live, "process": {"pid": 4_190_000 + number, "start_ticks": 1, "invocation_id": ident}}
        contracts.atomic_json(admitted / (ident + ".json"), dead, mode=0o600)
        seeded.append(ident + ".json")
    # A dead base of a resolution nothing names: the same restart removes it, never the unit's own base.
    dead_base = Path(services.runtime_base(identity, str(uuid.UUID(int=0xacc0de, version=4))))
    (dead_base / "invocations").mkdir(parents=True)
    (dead_base / "view/config").mkdir(parents=True)
    restart()
    settle()
    assert not set(seeded) & set(receipts()), "Dead receipts survived the next start"
    assert len(receipts()) <= 2, receipts()
    assert not dead_base.exists() and not dead_base.parent.exists(), "A dead resolution base survived the next start"
    assert (base / "current").is_symlink() and (base / "invocations").is_dir(), "The unit's own base was damaged"


def seed_operation_history(host, project, profile, entry, count=60):
    """Well-formed finished operations older than every real one."""
    import admission
    import contracts
    store = admission.AdmissionStore(host, profile["instance_id"])
    release = host.load_state(entry)["current"]["version"]
    bundle = host.read_registry()["tools"]["bundle_sha256"]
    seeded = []
    for number in range(count):
        identifier = str(uuid.UUID(int=0xacc00000 + number, version=4))
        store.record_operation({"id": release, "action": "restart", "release": release, "started_at": "2001-01-01T00:%02d:%02dZ" % divmod(number, 60),
                                "finished_at": "2001-01-01T00:59:59Z", "outcome": "succeeded", "phase": "health", "error": None,
                                "operation_id": identifier})
        invocation_id = format(0xacc00000 + number, "032x")
        store.cleanup_status(identifier, invocation_id, "complete")
        trail = admission.protected_directory(host, host.paths.state / "feature-operations" / identifier, 0o700)
        request = {"schema": 1, "operation_id": identifier, "action": "restart", "project": project, "profile": profile}
        result = {"ok": True, "version": release}
        contracts.atomic_json(trail / "owner.json", {"schema": 1, "operation_id": identifier, "instance_id": profile["instance_id"],
                              "bundle_sha256": bundle, "request_sha256": contracts.canonical_digest(request)}, mode=0o600)
        contracts.atomic_json(trail / "request.json", request, mode=0o600)
        contracts.atomic_json(trail / "result.json", result, mode=0o600)
        contracts.atomic_json(trail / "complete.json", {"schema": 1, "operation_id": identifier, "invocation_id": invocation_id,
                              "result_sha256": contracts.canonical_digest(result)}, mode=0o600)
        pins = admission.protected_directory(host, host.paths.p(admission.RUNTIME_PINS) / admission.OPERATION_PINS / identifier)
        contracts.atomic_json(pins / (format(number, "032x") + ".json"), {"seeded": True}, mode=0o600)
        seeded.append(identifier)
    return seeded


def history_inventory(host, entry, store):
    import admission
    history = store.history(entry, admission.history_pins(entry, host.load_state(entry), ()))
    runtime = store.runtime_resolutions(entry)
    config = host.paths.instance_config(entry["name"])
    return {"operations": {item.identifier for item in history.operations.values() if item.journal},
            "cleanup_owners": {item.identifier for item in history.operations.values() if item.owner},
            "reviews": set(history.review_trails),
            **{name: set((config / name).glob("*.json")) for name in admission.INTENT_DIRECTORIES},
            "resolutions": runtime.launches.keys() | runtime.unfinished}


def seed_runtime_history(host, entry, inventory):
    import admission
    import contracts
    import runtime_config
    from runtime_history_fixture import seed_launches
    launched = seed_launches(host, entry, 40)
    with host.lock("host"), host.lock(inventory.profile.instance_id):
        intents = {runtime_config.stage_service_secret_intent(host, entry, inventory.topology, inventory.profile, {})
                   for _ in range(40)}
        unfinished = host.paths.opt(entry["name"]) / "runtime" / str(uuid.uuid4())
        admission.protected_directory(host, unfinished)
        store = admission.AdmissionStore(host, inventory.profile.instance_id)
        generation = store.durable / "generations" / (uuid.uuid4().hex * 2 + "-" + uuid.uuid4().hex * 2 + ".json")
        contracts.atomic_json(generation, {"resolution_id": unfinished.name, "unit": asdict(inventory.identity("http")),
                              "launch_file": str(unfinished / "launch.json")}, mode=0o600)
        selected = store._selection()[0]
        pinned = {key for key in (selected.selected_resolution_id, selected.previous_resolution_id) if key}
        plan = host.paths.state / "feature-operations" / selected.admission.operation_id / "release-plan.json"
        review = contracts.read_json(plan)["public"]
        pinned.add(review["candidate_resolution"])
        config = host.paths.instance_config(entry["name"])
        inputs = [config / "service-secret-intents" / (review["private_intent_id"] + ".json")]
        if review.get("configuration_intent_id"):
            inputs.append(config / "configuration-intents" / (review["configuration_intent_id"] + ".json"))
        before = history_inventory(host, entry, store)
    return launched, intents, unfinished, generation, pinned, inputs, before


def assert_runtime_history_compacted(host, project, profile, entry, inventory, seeded):
    import admission
    launches, intents, unfinished, generation, pinned, inputs, previous = seeded
    store = admission.AdmissionStore(host, inventory.profile.instance_id)
    directory = host.paths.instance_config(entry["name"]) / "service-secret-intents"
    initial_launches, initial_intents = set(launches), set(intents)
    for turn in range(8):
        remaining = store.runtime_resolutions(entry).launches
        assert pinned <= remaining.keys() and all(path.is_file() for path in inputs), "The activation lost a referenced input"
        files = {path.stem for path in directory.iterdir()}
        counts = (len(initial_launches & remaining.keys()) + int(unfinished.exists()), len(initial_intents & files))
        current = history_inventory(host, entry, store)
        for family, old in previous.items():
            assert len(old - current[family]) <= admission.MAX_REMOVALS_PER_PASS, family
        assert_installed_resolutions(host, entry, inventory, remaining, just_restarted=turn == 0)
        use = json.loads(run([LAUNCHER, "status"], input=json.dumps(request(project, profile))).stdout)["admission_use"]
        for name, physical in (("runtime_resolutions", len(remaining)), ("service_secret_intents", len(files))):
            assert use[name]["used"] + use[name]["reclaimable"] == physical, (name, use[name], physical)
        families = ("runtime_resolutions", "service_secret_intents", "configuration_intents", "operations", "cleanup_owners")
        if counts == (0, 0) and all(use[name]["reclaimable"] == 0 for name in families):
            assert not generation.exists()
            return
        previous = current
        # Replaying the completed restart runs the request pass without restarting another unit.
        if turn < 7:
            action("restart", request(project, profile, operation_id=host.load_state(entry)["last_attempt"]["operation_id"]))
    raise AssertionError(("History did not converge within eight requests", counts))


def assert_installed_resolutions(host, entry, inventory, remaining, *, just_restarted=False):
    import admission
    import contracts
    store = admission.AdmissionStore(host, inventory.profile.instance_id)
    installed, loaded = services.unit_generations(host, entry)
    expected = {*inventory.units.values(), "foundry-admission-" + store.instance_id + ".service",
                "foundry-admission-open-" + store.instance_id + ".service"}
    assert expected <= installed.keys()
    if just_restarted:
        for name in inventory.units.values():
            assert loaded.get(name) == installed[name], ("Reloaded unit commands differ from disk", name)
    specs_by_resolution = {}
    for ref in set(installed.values()) | set(loaded.values()):
        record = contracts.read_json(store.durable / "generations" / ref.filename)
        assert ref.resolution in remaining and record["resolution_id"] == ref.resolution and record["unit"] == asdict(ref.unit)
        if ref.resolution not in specs_by_resolution:
            saved = contracts.read_json(host.paths.opt(entry["name"]) / "runtime" / ref.resolution / "launch.json")
            assert saved["resolution"]["id"] == ref.resolution
            deployment = contracts.Deployment.parse(saved["deployment"])
            specs_by_resolution[ref.resolution] = ({role.common.name: role for role in parse_topology(saved["topology"]).roles},
                                                   {spec.identity: spec for spec in deployment.units})
        roles, specs = specs_by_resolution[ref.resolution]
        assert record["launch_file"] == services.start_record(entry, ref.unit, roles[ref.unit.role], ref.resolution)
        spec = specs[ref.unit]
        assert contracts.canonical_digest(contracts.record_document(spec)) == ref.spec, ref.unit
    site = listeners.feature_site(host, entry).read_text()
    assert any(listeners.renders_site(entry, listeners._feature_inventory(host, entry, identifier), site)
               for identifier in remaining), "Cleanup removed the on-disk site's renderer"


def assert_history_compacted(host, project, profile, entry, seeded, selected_operation, real_before):
    """The restart after the seeding removed the oldest seeded operations, all their records, and nothing else."""
    import admission
    store = admission.AdmissionStore(host, profile["instance_id"])
    journals = {path.stem for path in (store.durable / "operations").iterdir()}
    cap = admission.MAX_REMOVALS_PER_PASS
    gone = [identifier for identifier in seeded if identifier not in journals]
    # Finished operations: the seeded ones and the real ones before the restart (the selected one is pinned).
    expected = min(max(len(seeded) + real_before - 1 - admission.ATTEMPT_HISTORY, 0), cap)
    assert len(gone) <= expected, (len(gone), expected)
    assert gone == seeded[:len(gone)], "The pass did not remove the oldest operations first"
    # The selected operation and the last attempt are intact; what remains is the window plus what is pinned.
    last = host.load_state(entry)["last_attempt"]["operation_id"]
    assert selected_operation in journals and last in journals and last != selected_operation
    assert len(journals) == real_before + 1 + len(seeded) - len(gone), len(journals)
    trails = {path.name for path in (host.paths.state / "feature-operations").iterdir()}
    pins = {path.name for path in (host.paths.p(admission.RUNTIME_PINS) / admission.OPERATION_PINS).iterdir()}
    owners = {path.stem for path in (store.durable / "cleanup").iterdir()}
    for identifier in gone:
        assert not {identifier} & (trails | pins | owners), "A removed operation left records behind"
    for identifier in seeded[len(gone):]:
        assert {identifier} <= journals & trails & pins & owners, "A kept operation lost a record"
    usage = json.loads(run([LAUNCHER, "status"], input=json.dumps(request(project, profile))).stdout)["admission_use"]["operations"]
    assert usage["bound"] == admission.MAX_OPERATION_RECORDS and usage["used"] + usage["reclaimable"] == len(journals), (usage, len(journals))
    selected = store._selection()[0].admission.operation_id
    pinned = {last, selected}
    assert usage["reclaimable"] == max(len(journals - pinned) - admission.ATTEMPT_HISTORY, 0), usage
    return len(gone)


def next_release(host, project, profile, inventory, entry, source, count, external_listeners=None, *, separate_account):
    """Plan and activate a release newer than every retained one, with this many copies."""
    from contracts import VERSION_PATTERN
    from feature_lifecycle import load
    from topology import BUILTIN_COMMANDS
    archive = shared.WORK / f"feature-copies-{count}.tar.gz"
    releases = host.paths.opt(entry["name"]) / "releases"
    newest = max(path.name for path in releases.iterdir() if VERSION_PATTERN.fullmatch(path.name))
    stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime(release_version_time(newest) + 1))
    version = stamp + "-" + hashlib.sha256((inventory.deployment.release + str(count) + uuid.uuid4().hex).encode()).hexdigest()[:40]
    _, target, _, _ = feature_archive(source, archive, profile["host"]["host_id"],
                                      confined=True, copies=count, version=version,
                                      external_listeners=external_listeners, separate_account=separate_account)
    activation = request(project, profile, archive=str(archive), archive_sha256=digest(archive), operation_id=str(uuid.uuid4()))
    plan = action("release-plan", activation)
    assert plan["start_check"] == {name: "can_start" for name in plan["enabled_roles"] if name.partition("@")[0] in BUILTIN_COMMANDS}
    result = action("activate", {**activation, "plan_token": plan["plan_token"]})
    assert result["ok"] and result["profile_update"] == target
    _, entry = host.require_identity(project, target)
    _, _, inventory, _ = load(host, entry)
    return plan, result, target, inventory, entry


def numbered_count_changes(host, project, profile, inventory, entry, source):
    import admission
    from copy_enablement import removed_enablement
    from contracts import ClosureEvidence, ClosureStage, UnitIdentity
    from feature_lifecycle import load
    original_profile = copy.deepcopy(profile)
    original_count = profile["placement"][COPIES_ROLE]
    previous = assert_numbered_copies(host, inventory, entry, original_count)
    original_snapshot = previous
    private_paths = check_copy_consumers(host, entry, inventory)
    original_secrets = {name: Path(path).read_bytes() for name, path in private_paths.items()}

    def resize(count, declared=None, separate_account=None):
        """Deploy another number of copies. separate_account can also move one program to another account."""
        nonlocal profile, inventory, entry, previous, private_paths
        account = inventory.roles[accounts.ROLE].separate_account
        separate_account = account if separate_account is None else separate_account
        moved = separate_account is not account
        before_units = set(inventory.copies(COPIES_ROLE))
        after_units = {UnitIdentity(profile["instance_id"], COPIES_ROLE, ordinal) for ordinal in range(1, count + 1)}
        added, removed, survivors = after_units - before_units, before_units - after_units, before_units & after_units
        reviewed = declared != profile.get("external_listeners")
        plan, result, profile, inventory, entry = next_release(host, project, profile, inventory, entry, source, count,
                                                               declared, separate_account=separate_account)
        assert ("external_listeners" in plan) is reviewed, "The review must name a changed declaration, and only that"
        assert set(plan["added_units"]) == set(unit_selection_names(sorted(added)))
        assert set(plan["removed_units"]) == set(unit_selection_names(sorted(removed)))
        if moved:  # Beside shared directories, a change of one running program restarts all of them.
            assert plan["retained_units"] == []
        else:
            assert {accounts.ROLE, *unit_selection_names(sorted(survivors))} <= set(plan["retained_units"])
        current = assert_numbered_copies(host, inventory, entry, count)
        for identity in survivors:
            lasting = ("state", "marker") if moved else previous[identity]
            assert all(current[identity][name] == previous[identity][name] for name in lasting), \
                "Count change disturbed a surviving copy"
        if removed:
            store = admission.AdmissionStore(host, profile["instance_id"])
            closure = admission.read_owned(host, store.runtime / "boot.json", ClosureEvidence.parse)
            assert closure.stage is ClosureStage.APPLICATION_CLOSED and removed <= set(closure.units)
            assert closure.backend_exit_sha256 and closure.old_reference_isolation_sha256
        for identity in removed:
            assert removed_enablement(host, entry)[identity] is True
            old = previous[identity]
            services.stopped_unit(host, old["unit"])
            assert not Path("/etc/systemd/system", old["unit"]).exists(), "Removed copy unit was retained"
            runtime = host.paths.p("/run/foundry/services/" + identity.instance_id)
            name = identity.record_key
            assert not any((resolution / name).exists() for resolution in runtime.iterdir() if resolution.is_dir()), \
                "Removed copy runtime view was retained"
            assert Path(old["state"], "identity.json").read_bytes() == old["marker"], "Shrink deleted persistent copy data"
        private_paths = check_copy_consumers(host, entry, inventory, previous_paths=private_paths)
        previous = current
        return result

    external.start()
    resize(4, external.declaration())
    external.assert_verified()
    rollback_target = inventory.deployment.release
    restored_snapshot = previous
    resize(2, separate_account=True)
    accounts.check(host, inventory, entry)
    import backup
    files, metadata = backup._archive_files(host, entry)
    import runtime_config
    prefix = "instances/" + entry["name"] + "/"
    configuration = host.paths.instance_config(entry["name"])
    assert all(prefix + Path(path).relative_to(configuration).as_posix() in files
               for path in runtime_config.service_secret_snapshot_paths(host, entry))
    receipt = action("backup-run", request(project, profile, kind="full"), timeout=1800)
    assert receipt["status"] == "complete"
    acceptance_copies_ops.assert_copies_operations(host, project, profile, role=COPIES_ROLE, backup_id=receipt["backup_id"])
    rollback = request(project, profile, target=rollback_target, expected_current=inventory.deployment.release,
                       operation_id=str(uuid.uuid4()))
    # The first run publishes drill evidence that the rollback review binds.
    before_review_seconds, _, _ = run_scheduled_diff_backup(host, project, profile)
    reviewed = action("release-plan", rollback)
    assert reviewed["action"] == "rollback" and reviewed["release"] == rollback_target
    restored = reviewed["restored_copies"]
    assert {(item["role"], item["ordinal"], item["enabled"], item["evidence"]) for item in restored} == {
        (COPIES_ROLE, 3, True, "recorded"), (COPIES_ROLE, 4, True, "recorded")}
    in_gap_seconds, revision_reviewed, revision_confirmed = run_scheduled_diff_backup(host, project, profile)
    result = action("rollback", {**rollback, "plan_token": reviewed["plan_token"]})
    assert result["ok"]
    print("PASS stale-confirm scheduled-backup " + json.dumps({
        "before_review_seconds": round(before_review_seconds, 3),
        "in_gap_seconds": round(in_gap_seconds, 3),
        "revision_reviewed": revision_reviewed,
        "revision_confirmed": revision_confirmed,
    }), flush=True)
    profile = result["profile_update"]
    external.assert_verified()  # The rollback restored the declaration of that release.
    external.stop()
    _, entry = host.require_identity(project, profile)
    _, _, inventory, _ = load(host, entry)
    current = assert_numbered_copies(host, inventory, entry, 4)
    assert set(inventory.copies(COPIES_ROLE)) <= set(services.enabled_units(host, inventory.units))
    for identity, prior in restored_snapshot.items():
        assert current[identity]["state"] == prior["state"] and current[identity]["marker"] == prior["marker"]
    private_paths = check_copy_consumers(host, entry, inventory, previous_paths=private_paths)
    previous = current
    accounts.check(host, inventory, entry, returned=True)
    # Keep the rollback proof above, then exercise regrowth to the original profile.
    resize(2)
    retained_enablement = removed_enablement(host, entry)
    for count in (original_count, original_count + 1, original_count):
        last_deploy = resize(count, separate_account=True)
    accounts.check(host, inventory, entry, returned=True)
    assert profile == original_profile, "Copies scenario did not restore the original archive profile"
    assert set(inventory.copies(COPIES_ROLE)) <= set(services.enabled_units(host, inventory.units))
    assert removed_enablement(host, entry) == retained_enablement, "Regrowth consumed removed-copy enablement history"
    for identity, prior in original_snapshot.items():
        assert previous[identity]["state"] == prior["state"] and previous[identity]["marker"] == prior["marker"], \
            "Regrowth replaced retained copy state"
    assert all(Path(private_paths[name]).read_bytes() == value for name, value in original_secrets.items()), \
        "Regrowth replaced a retained copy secret"
    return profile, inventory, entry, last_deploy


def boot_report_instance(document, instance):
    return next(item["boot_admission"] for project in document["projects"] for item in project["instances"]
                if item["instance_id"] == instance)


def assert_payload_inventory(project, profile, count):
    payload = json.dumps(request(project, profile))
    report = json.loads(run([LAUNCHER, "report"], input=payload).stdout)
    item, = report["projects"][0]["instances"]
    assert item["instance_id"] == profile["instance_id"]
    assert item["admission_use"]["server_releases"] == profile["retention"]["server_releases"]
    for family in ("releases", "artifact_trees"):
        block = item["admission_use"][family]
        assert block["used"] == block["observed"] == count and not block["inventory_incomplete"]
        assert block["reclaimable"] == (None if family == "releases" else 0)
        assert block["detached"] == 0 and block["bound"] is None
    public = json.loads(run(["runuser", "-u", "nobody", "--", HOST_PATHS["report"]], check=False).stdout)
    item, = public["projects"][0]["instances"]
    assert item["instance_id"] == profile["instance_id"] and "admission_use" not in item


def assert_declaration(host, entry, version):
    import release
    from contracts import canonical_digest
    manifest = read_json(release.release_path(host, entry, version) / "manifest.json")
    proof = release.declaration_index(host, entry, manifest)
    info = proof.stat()
    assert info.st_uid == 0 and info.st_mode & 0o7777 == 0o600 and info.st_nlink == 1
    assert release.target_declaration(host, entry, manifest)["manifest_sha256"] == canonical_digest(manifest)
    return manifest


def baseline_tools(directory):
    """Read only the published tool members from the exact baseline module ZIP."""
    from urllib.request import urlopen
    from zipfile import ZipFile
    from upgrades import REHEARSAL_FILES
    package = "github.com/weiloon1234/Foundry-Go@v0.64.3/tools/deploy/"
    url = "https://proxy.golang.org/github.com/weiloon1234/%21foundry-%21go/@v/v0.64.3.zip"
    limit = 128 * 1024 * 1024
    with urlopen(url, timeout=45) as response:
        archive = response.read(limit + 1)
    assert len(archive) <= limit
    with ZipFile(io.BytesIO(archive)) as modules:
        for member in modules.infolist():
            if member.is_dir() or not member.filename.startswith(package):
                continue
            name = member.filename.removeprefix(package)
            parts = name.split("/")
            assert parts and all(part not in ("", ".", "..") for part in parts)
            if (name == "protocol.json" or name in REHEARSAL_FILES
                    or len(parts) == 2 and parts[0] == "lib" and name.endswith((".py", ".json"))
                    or len(parts) == 2 and parts[0] == "server" and name.endswith(".py")
                    or len(parts) == 3 and parts[:2] == ["server", "templates"]):
                assert member.file_size <= 4 * 1024 * 1024
                path = directory / name
                path.parent.mkdir(parents=True, exist_ok=True)
                with path.open("xb") as target:
                    target.write(modules.read(member))
    return directory


def apply_retention_tools(host, project, profile, previous):
    from acceptance_upgrade import invoke
    from upgrades import protocol, tool_bundle
    tools = Path(__file__).resolve().parents[1]
    registry = host.read_registry()
    assert registry["shared"].get("backup"), "Baseline must configure backups before the tools upgrade"
    record = registry["tools"]
    assert (previous / "lib/release_publication.py").is_file()
    assert not (previous / "lib/release_retention.py").exists()
    assert protocol(previous)["generation"] == protocol(tools)["generation"] == 20
    assert record["bundle_sha256"] == tool_bundle(previous, installed=True)[2]
    _, entry = host.require_identity(project, profile)
    releases = host.paths.opt(entry["name"]) / "releases"
    before = {path.name for path in releases.iterdir()}
    envelope = request(project, profile)
    planned = invoke("tools-plan", envelope, tools=tools)
    assert planned["upgrade"]["from_digest"] == record["bundle_sha256"]
    assert invoke("tools-apply", {**envelope, "plan_token": planned["plan_token"]}, tools=tools)["outcome"] == "succeeded"
    active_path = host.read_registry()["tools"]["active_path"]
    assert active_path != record["active_path"]
    loaded = host.run(["systemctl", "show", "foundry-backup-diff-cluster.service", "--property=ExecStart", "--value"])
    assert f"/usr/bin/python3 -I {active_path}/lib/backup.py scheduled diff cluster" in loaded.stdout
    timer = "foundry-backup-diff-cluster.timer"
    assert host.run(["systemctl", "is-enabled", timer]).stdout.strip() == "enabled"
    assert host.run(["systemctl", "is-active", timer]).stdout.strip() == "active"
    assert {path.name for path in releases.iterdir()} == before


RETENTION_MANAGER = """
from contextlib import contextmanager
import json, os, sys, time
from pathlib import Path

bundle, mode = sys.argv[1:3]
sys.path[:0] = [bundle + '/lib', bundle + '/server']
import release_retention as retention

if mode == 'after-detach':
    retention.delete_detached = lambda *args: os._exit(79)
elif mode == 'during-deletion':
    def partial(fd, device):
        os.unlink('manifest.json', dir_fd=fd)
        os._exit(79)
    retention.unlink_contents = partial
elif mode == 'measure':
    sys.argv[:] = ['manage.py', 'activate']
    import manage

    collect, delete, maps = retention.collect, retention.delete_detached, retention.collect_maps
    def measured(host, *args):
        locked = []
        original = host.lock
        @contextmanager
        def lock(name, **kwargs):
            with original(name, **kwargs):
                before = time.monotonic()
                try:
                    yield
                finally:
                    if name == 'host':
                        locked.append(time.monotonic() - before)
        host.lock = lock
        try:
            return collect(host, *args)
        finally:
            host.lock = original
            print('RETENTION_LOCK ' + json.dumps(locked), file=sys.stderr)
    def timed(path, identity, result):
        before = time.monotonic()
        delete(path, identity, result)
        print('RETENTION_DELETE ' + json.dumps({'version': path.name.rsplit('.', 1)[0],
              'seconds': time.monotonic() - before}), file=sys.stderr)
    def timed_maps(*args):
        before = time.monotonic()
        try:
            return maps(*args)
        finally:
            print('RETENTION_MAPS ' + json.dumps(time.monotonic() - before), file=sys.stderr)
    retention.collect, retention.delete_detached, retention.collect_maps = measured, timed, timed_maps
    raise SystemExit(manage.main())
else:
    raise AssertionError('unknown retention fixture mode')

from contracts import read_json
from host import Host
root = Path(sys.argv[3])
print(json.dumps(retention.collect(Host(), read_json(root / 'request.json'), read_json(root / 'owner.json'),
                                  read_json(root / 'result.json'))))
"""


OPENER_PAUSE = """
import os, runpy, signal, sys
sys.path.insert(0, sys.argv[1] + '/lib')
import feature_lifecycle
original = feature_lifecycle.open_boot
def paused(*args):
    os.kill(os.getpid(), signal.SIGSTOP)
    return original(*args)
feature_lifecycle.open_boot = paused
runtime = runpy.run_path(sys.argv[2])
raise SystemExit(runtime['main'](sys.argv[3:]))
"""


@contextmanager
def sampled_opener_override(host, opener):
    path = Path("/run/systemd/system", opener + ".d", "retention-fixture.conf")
    path.parent.mkdir(parents=True, exist_ok=True)
    bundle = host.paths.p(host.read_registry()["tools"]["active_path"])
    wrapper = shared.WORK / "pause-sampled-opener.py"
    wrapper.write_text(OPENER_PAUSE)
    import shlex
    fragment = Path(manager_fields(opener, "FragmentPath")["FragmentPath"])
    command = next(shlex.split(line.removeprefix("ExecStart=")) for line in fragment.read_text().splitlines()
                   if line.startswith("ExecStart="))
    args = [*command[:2], str(wrapper), str(bundle), *command[2:]]
    path.write_text("[Service]\nExecStart=\nExecStart=" + services.command_line(args) + "\n")
    try:
        yield
    finally:
        path.unlink()


@contextmanager
def wait_for_sampled_opener(opener):
    def sampled():
        row = manager_fields(opener, "MainPID", "ControlPID", "ActiveState")
        pid = max(int(row["MainPID"]), int(row["ControlPID"]))
        if pid and row["ActiveState"] == "activating":
            return pid if Path(f"/proc/{pid}/stat").read_text().rsplit(") ", 1)[1].startswith("T ") else None

    pid = wait_for(sampled, "Opener did not pause after sampling its selection", timeout=180)
    try:
        yield
    finally:
        os.kill(pid, signal.SIGCONT)


def release_version_time(version):
    from calendar import timegm

    return timegm(time.strptime(version.split("-", 1)[0], "%Y%m%dT%H%M%SZ"))


def seed_release_removal_window(releases, keep, outside, prepare):
    from release import valid_version

    def canonical_names():
        return sorted((path.name for path in releases.iterdir()
                       if valid_version(path.name) and not path.is_symlink() and path.is_dir()), reverse=True)

    before = canonical_names()
    excluded = set(outside.values())
    assert excluded <= set(before), f"Missing retention fixtures: {outside=}, {keep=}, canonical={before}"
    newest = max(excluded)
    newer = sum(name > newest for name in before)
    needed = max(0, keep - newer)
    latest = release_version_time(before[0])
    published = []
    for offset in range(1, needed + 1):
        stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime(latest + offset))
        version = stamp + "-abcdef12"
        prepare(version)
        published.append(version)
    after = canonical_names()
    assert (excluded | set(published)) <= set(after) and excluded.isdisjoint(after[:keep]), (
        f"Retention fixtures must be present and outside the window: {outside=}, {keep=}, {newer=}, "
        f"{needed=}, {published=}, newest_window={after[:keep]}, canonical={after}"
    )
    return after


def prepare_retention_stock(host, entry, template, version, *, representative=False):
    """Write one disposable retained release with exact file hashes and a real declaration."""
    import release
    from contracts import atomic_json

    files = {"artisan": b"unused fixture executable\n", "config/deploy.toml": b"# retention fixture\n",
             "public/index.html": b"acceptance asset\n", f"private-source-maps/{version}/app.js.map": b"{}\n"}
    if representative:
        files.update({f"public/retention-fixture/{i:04}.txt": b"acceptance asset\n" for i in range(2061)})
        files["public/retention-fixture/payload.bin"] = b"\0" * (100 * 1024 * 1024)
    manifest = {key: value for key, value in template.items() if key != "deployment"}
    manifest.update(schema=release.SCHEMA, version=version,
                    files={name: hashlib.sha256(data).hexdigest() for name, data in files.items()})
    release.validate_manifest(manifest, entry, reviewed=True)
    path = release.release_path(host, entry, version)
    with host.lock("host"), host.lock(entry["profile"]["instance_id"]):
        path.mkdir()
        for name, data in files.items():
            target = path / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
        atomic_json(path / "manifest.json", manifest, mode=0o644)
        release.persist_declaration(host, entry, manifest, entry["topology"], entry["profile"])
    return path


def print_retention_mountinfo(host):
    from contracts import MAX_JSON
    from release_retention import _mount_point

    try:
        with host.paths.p("/proc/self/mountinfo").open("rb") as stream:
            data = stream.read(MAX_JSON + 1)
    except OSError as error:
        print("RETENTION_MOUNTINFO " + json.dumps({"read_error": type(error).__name__}), flush=True)
        return

    *rows, tail = data.split(b"\n")
    for number, row in enumerate(rows, 1):
        try:
            _mount_point(row)
        except DeployError:
            print("RETENTION_MOUNTINFO_ROW " + json.dumps({"line": number, "row": os.fsdecode(row)}), flush=True)
    if tail and len(data) <= MAX_JSON:
        print("RETENTION_MOUNTINFO_ROW " + json.dumps({"line": len(rows) + 1, "row": os.fsdecode(tail),
                                                       "unterminated": True}), flush=True)
    print("RETENTION_MOUNTINFO " + json.dumps({"bytes_read": len(data), "over_limit": len(data) > MAX_JSON,
                                             "ends_with_newline": data.endswith(b"\n")}), flush=True)


def assert_feature_release_removal(host, project, profile, inventory, entry, source, original_activation):
    import admission
    import feature_lifecycle as lifecycle
    import operations
    import release
    import release_retention
    from acceptance_upgrade import invoke
    from contracts import contract_uuid

    started = phase_started = time.monotonic()

    def passed(label, **details):
        nonlocal phase_started
        now = time.monotonic()
        print(f"PASS retention {label} " + json.dumps({"elapsed_seconds": round(now - phase_started, 3), **details}),
              flush=True)
        phase_started = now

    application = host.paths.opt(entry["name"])
    releases = application / "releases"
    detached = application / "releases-removing"
    copies = profile["placement"][COPIES_ROLE]
    store = admission.AdmissionStore(host, profile["instance_id"])

    def collect_receipt(root, unit_rows=None):
        from unittest.mock import patch

        run_command = host.run
        state_queries = {"--property=" + fields for fields in
                         (release_retention.SETTLED_FIELDS, release_retention.INVOCATION_FIELDS)}

        def observe(args, **kwargs):
            result = run_command(args, **kwargs)
            if args[:3] == ["systemctl", "show", "--all"] and args[3] in state_queries:
                unit_rows.append({"units": args[5:], "returncode": result.returncode, "rows": result.stdout})
            return result

        active = host.paths.p(host.read_registry()["tools"]["active_path"])
        with ExitStack() as stack:
            stack.enter_context(patch.object(release_retention, "__file__", str(active / "lib/release_retention.py")))
            if unit_rows is not None:
                stack.enter_context(patch.object(host, "run", side_effect=observe))
            return release_retention.collect(host, read_json(root / "request.json"), read_json(root / "owner.json"),
                                             read_json(root / "result.json"))

    def archive_for(version, **kwargs):
        archive = shared.WORK / (version + ".tar.gz")
        feature_archive(source, archive, profile["host"]["host_id"], confined=True, copies=copies, version=version,
                        separate_account=True, **kwargs)
        return archive

    def arguments(archive):
        return request(project, profile, archive=str(archive), archive_sha256=digest(archive))

    def old(index):
        return f"20000101T0000{index:02}Z-abcdef12"

    def prepare(version):
        archive = archive_for(version)
        value = arguments(archive)
        with host.lock("host"), host.lock(store.instance_id):
            manifest = release.unpack_archive(host, archive, None, entry, value["archive_sha256"], reviewed=True)
            declaration = ReleaseDeclaration.parse(manifest["deployment"])
            topology = parse_topology(declaration.topology_json)
            lifecycle.prepare_release(host, entry, value, manifest, declaration, topology, parse_profile(profile, topology))
            operations.clean_staging(host, entry, value["operation_id"])
        return archive

    # Give each reader a distinct release beyond the configured window and
    # require removal of a release with no reader in the same pass.
    origins = store._retained_records(inventory.resolution)
    held = inventory.identity(COPIES_ROLE, copies)
    continuing = inventory.identity("relay")
    assert {held, continuing} <= origins.keys(), (
        f"Missing retained origins: held={held.record_key}, continuing={continuing.record_key}, "
        f"retained={sorted(unit.record_key for unit in origins)}"
    )
    readers = {label: lifecycle.load_resolution(host, entry, origins[unit]["resolution_id"])[0].deployment.release
               for label, unit in (("held", held), ("continuing", continuing))}
    current = inventory.deployment.release
    template = read_json(releases / current / "manifest.json")

    def seed(version, *, representative=False):
        return prepare_retention_stock(host, entry, template, version, representative=representative)

    control = old(0)
    assert len(set(readers.values()) | {current, control}) == 4, (
        f"Retention readers, current release and control must be distinct: {readers=}, {current=}, {control=}"
    )
    assert not (releases / control).exists(), f"Expected a new unreferenced control release: {control}"
    seed(control)
    window = seed_release_removal_window(releases, profile["retention"]["server_releases"],
                                         {**readers, "control": control}, seed)
    for version in (*readers.values(), control):
        assert_declaration(host, entry, version)
    held_unit = inventory.units[held]
    continuing_unit = inventory.units[continuing]
    invocation = manager_fields(continuing_unit, "InvocationID")["InvocationID"]
    lifecycle.stop_units(host, inventory, {held})
    with single_copy_hold(host, entry, inventory, held):
        operation = host.load_state(entry)["last_attempt"]["operation_id"]
        unit_rows = []
        observed = collect_receipt(operations.directory(host, contract_uuid(operation)), unit_rows)["release_retention"]
        if observed["remaining_removable"] is None or observed["removed"] < 1:
            print("RETENTION_REFUSAL " + json.dumps({"release_retention": observed, "unit_queries": unit_rows}), flush=True)
            if observed.get("reason") == "mount_table":
                print_retention_mountinfo(host)
            units = sorted(set(inventory.units.values()) | set(services.admission_units(store.instance_id)))
            for start in range(0, len(units), 64):
                group = units[start:start + 64]
                sample = run(["systemctl", "show", "--all", "--property=" + release_retention.INVOCATION_FIELDS,
                              "--no-pager", *group], check=False, timeout=10)
                print("RETENTION_UNIT_SNAPSHOT " + json.dumps({"units": group, "returncode": sample.returncode,
                                                              "rows": sample.stdout}), flush=True)
            raise AssertionError(observed)
        assert not (releases / control).exists(), (control, observed)
        assert all((releases / version).is_dir() for version in readers.values()), (readers, observed)
        assert manager_fields(held_unit, "ActiveState")["ActiveState"] == "inactive"
        assert manager_fields(continuing_unit, "InvocationID")["InvocationID"] == invocation
    passed("removed the control and preserved the held and continuing origins")
    run(["systemctl", "start", held_unit])

    prepare(old(1))
    stale = request(project, profile, target=old(1), expected_current=inventory.deployment.release)
    stale_review = action("release-plan", stale)
    pending = arguments(archive_for(old(2), pending_secret=True))
    pending_result = json.loads(run([LAUNCHER, "release-plan"], input=json.dumps(pending), check=False).stdout)
    assert pending_result["ok"] is False and pending_result["required_service_secrets"]
    assert (operations.directory(host, pending["operation_id"]) / "prepared-release.json").is_file()
    retired = prepare(old(3))
    representative = seed(old(4), representative=True)
    entries = list(representative.rglob("*"))
    print("RETENTION_TREE " + json.dumps({"version": representative.name, "entries": len(entries),
          "bytes": sum(path.stat().st_size for path in entries if path.is_file())}), flush=True)
    for index in (5, 6):
        seed(old(index))

    map_root = host.paths.data(entry["name"]) / "private-source-maps"
    retained_map = map_root / current
    assert retained_map.is_dir()
    pruned_maps = [map_root / old(index) for index in (0, 3, 4, 5, 6)]
    run(["runuser", "-u", entry["name"], "--", "python3", "-c", """
from pathlib import Path
import sys
for name in sys.argv[1:]:
    path = Path(name)
    path.mkdir(mode=0o700)
    (path / 'fixture.js.map').write_text('{}')
""", *(str(path) for path in pruned_maps)])

    start = max(int(time.time()) + 60, release_version_time(window[0]))
    active = host.paths.p(host.read_registry()["tools"]["active_path"])
    manager = [sys.executable, "-B", "-c", RETENTION_MANAGER, str(active)]
    stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime(start + 1))
    value = arguments(archive_for(stamp + "-" + uuid.uuid4().hex))
    value["plan_token"] = action("release-plan", value)["plan_token"]
    process = run([*manager, "measure"], input=json.dumps(value), check=False, timeout=1800)
    assert process.returncode == 0, "Retention deployment did not succeed"
    measured = json.loads(process.stdout)
    assert measured["ok"] and measured["release_retention"]["removed"] == 4, measured["release_retention"]
    assert all((releases / old(i)).is_dir() for i in (1, 2)) and not (releases / old(3)).exists()
    timings = {"host_lock_seconds": [], "deletions": []}
    for line in process.stderr.splitlines():
        label, _, value_json = line.partition(" ")
        if label == "RETENTION_LOCK":
            timings["host_lock_seconds"].extend(json.loads(value_json))
        elif label == "RETENTION_DELETE":
            timings["deletions"].append(json.loads(value_json))
        elif label == "RETENTION_MAPS":
            timings["map_seconds"] = json.loads(value_json)
        else:
            continue
        print(line, flush=True)
    assert len(timings["host_lock_seconds"]) == 1 and len(timings["deletions"]) == 4, timings
    assert {job["version"] for job in timings["deletions"]} == {old(i) for i in range(3, 7)}, timings
    assert timings["map_seconds"] >= 0
    assert measured["release_retention"]["maps_removed"] >= len(pruned_maps), measured["release_retention"]
    assert all(not path.exists() for path in pruned_maps) and retained_map.is_dir()
    passed("measured four removals", **timings)

    # Isolate each process cut using the same fully committed activation receipt.
    root = operations.directory(host, value["operation_id"])
    receipt = read_json(root / "result.json")

    def cut(mode):
        process = run([*manager, mode, str(root)], check=False, timeout=30)
        assert process.returncode == 79, f"Collector did not reach {mode}: {process.returncode}"
        assert receipt["ok"] and action("activate", value) == receipt

    before = {path.name for path in detached.iterdir()}
    seed(old(7))
    cut("after-detach")
    intact = {path.name for path in detached.iterdir()} - before
    assert old(7) in {name.rsplit(".", 1)[0] for name in intact}
    assert all((detached / name / "manifest.json").is_file() for name in intact)
    assert all(not (releases / name.rsplit(".", 1)[0]).exists() for name in intact)
    passed("cut after detach preserved intact detached trees and the deploy receipt")
    seed(old(8))
    cut("during-deletion")
    partials = {path.name for path in detached.iterdir()} - before - intact
    incomplete = {name.rsplit(".", 1)[0] for name in partials if not (detached / name / "manifest.json").exists()}
    assert incomplete == {old(8)} and not (releases / old(8)).exists(), (partials, incomplete)
    passed("cut during deletion left a partial detached tree and a successful receipt")
    names_before = {name: (detached / name).stat().st_ino for name in intact | partials}
    later = collect_receipt(root)
    assert later["release_retention"]["detached"] == len(before | intact | partials), later["release_retention"]
    assert all((detached / name).stat().st_ino == inode for name, inode in names_before.items())
    assert all((releases / old(i)).is_dir() for i in (1, 2))
    invoke("rollback", {**stale, "plan_token": stale_review["plan_token"]}, error="stale_plan")

    current_entry = host.require_identity(project, profile)[1]
    state = host.load_state(current_entry)
    rollback = request(project, profile, target=state["previous"]["version"], expected_current=state["current"]["version"])
    review = action("release-plan", rollback)
    assert action("rollback", {**rollback, "plan_token": review["plan_token"]})["version"] == rollback["target"]
    passed("rollback selected the previous release")
    missing = request(project, profile, target=old(3), expected_current=rollback["target"])
    absent = invoke("release-plan", missing, error="rollback_payload_absent")
    assert absent["error"]["detail"] == "The target release is no longer on this host. Deploy that source again."
    passed("rollback to a removed release returned rollback_payload_absent")
    conflict = shared.WORK / "retention-conflict.tar.gz"
    feature_archive(source, conflict, profile["host"]["host_id"], confined=True, copies=copies, version=old(3),
                    extra_files={"public/changed.txt": b"changed fixture"}, separate_account=True)
    invoke("release-plan", arguments(conflict), error="release_conflict")
    uploaded = arguments(retired)
    plan = action("release-plan", uploaded)
    assert plan["release"] == old(3)
    assert assert_declaration(host, current_entry, old(3))["version"] == old(3)
    restored = action("activate", {**uploaded, "plan_token": plan["plan_token"]})
    assert restored["ok"] and restored["version"] == old(3)
    original_maps = releases / old(3) / "private-source-maps" / old(3)
    members = [path for path in original_maps.rglob("*") if path.is_file()]
    assert members and all(digest(map_root / old(3) / path.relative_to(original_maps)) == digest(path) for path in members)
    passed("same-version upload refused changed bytes and activated the original archive")

    # A measured deployment may still pin the first release through its previous
    # selection. The rollback and re-upload have now replaced those origins.
    original_receipt = read_json(operations.directory(host, original_activation["operation_id"]) / "result.json")
    assert not (releases / original_receipt["version"]).exists(), (original_receipt["version"], restored["release_retention"])
    assert action("activate", original_activation) == original_receipt
    passed("replay returned the original receipt after its release was removed")

    _, entry = host.require_identity(project, profile)
    _, _, inventory, _ = lifecycle.load(host, entry)
    root = operations.directory(host, uploaded["operation_id"])
    control = seed(old(9))
    before_cold = time.monotonic() - started

    def check_paused_opener():
        nonlocal phase_started
        phase_started = time.monotonic()
        refused = collect_receipt(root)
        assert refused["ok"] and refused["release_retention"] == {
            "removed": 0, "remaining_removable": None, "detached": 0,
            "inventory_incomplete": True, "reason": "coordinator_unsettled"}, refused["release_retention"]
        assert control.is_dir()
        paused_seconds = time.monotonic() - phase_started
        passed("refused removal while the sampled opener was paused")
        print("RETENTION_TOTAL " + json.dumps({"elapsed_seconds": round(before_cold + paused_seconds, 3)}),
              flush=True)

    return inventory, entry, check_paused_opener


def assert_bounded_receipts(host, profile, inventory):
    """Every new selection starts units under a new resolution; each unit still holds at most two receipts."""
    import admission
    import re
    store = admission.AdmissionStore(host, profile["instance_id"])
    for identity in inventory.units:
        admitted = store.runtime / "admitted" / identity.record_key
        held = [path.name for path in admitted.iterdir() if re.fullmatch(r"[a-f0-9]{32}\.json", path.name)]
        assert len(held) <= 2, (identity.record_key, held)


def assert_stop(host, project, profile, topology, inventory):
    result = action("stop", request(project, profile, operation_id=str(uuid.uuid4())))
    assert result["ok"] and result["status"] == "stopped", result
    for unit in inventory.units.values():
        assert run(["systemctl", "is-active", "--quiet", unit], check=False).returncode != 0
    assert not services.enabled_units(host, inventory.units)
    public_observation(host, topology, profile)


def assert_refusal_reports(host, project, profile, root_report):
    import admission
    instance = profile["instance_id"]
    status = json.loads(run([LAUNCHER, "status"], input=json.dumps(request(project, profile))).stdout)
    failure = status["boot_admission"]["boot"]["last_failure"]
    assert failure.keys() == {"error_code", "failed_at", "boot_id"}
    assert failure["error_code"] == "network_backend_alive" and failure["boot_id"] == admission.boot_id(host)
    assert valid_timestamp(failure["failed_at"])
    finding = {"code": "boot_coordinator_failed", "instance_id": instance}
    for document, observation in ((status, status["boot_admission"]), (root_report, boot_report_instance(root_report, instance))):
        boot = observation["boot"]
        assert (boot["active_state"], boot["result"], boot["last_failure"]) == ("failed", "exit-code", failure)
        assert int(boot["exec_main_start_timestamp_monotonic"]) > 0 and "invocation_id" in boot
        assert finding in document["problems"]
    print("PASS live boot refusal attributed by root status and root report", flush=True)
    return failure


def assert_degraded_deploy(host, entry, result):
    import operations
    from contracts import canonical_digest
    instance = entry["profile"]["instance_id"]
    operation = host.load_state(entry)["last_attempt"]["operation_id"]
    trail = operations.directory(host, operation)
    receipt = read_json(trail / "result.json")
    assert receipt["ok"] is True and receipt["status"] == "healthy"
    assert read_json(trail / "complete.json")["result_sha256"] == canonical_digest(receipt)
    assert result["ok"] is True and result["status"] == "degraded"
    assert {"code": "boot_coordinator_failed", "instance_id": instance} in result["problems"]
    print("PASS reviewed deploy committed over a failed coordinator with degraded health", flush=True)


def assert_cold_admission_reports(project, profile, failure):
    instance = profile["instance_id"]
    status = json.loads(run([LAUNCHER, "status"], input=json.dumps(request(project, profile))).stdout)
    reported = json.loads(run([HOST_PATHS["report"]]).stdout)
    for document, observation in ((status, status["boot_admission"]), (reported, boot_report_instance(reported, instance))):
        boot = observation["boot"]
        assert (boot["active_state"], boot["result"], boot["last_failure"]) == ("active", "success", failure)
        assert observation["closure"]["state"] == "current"
        assert {"code": "boot_coordinator_failed", "instance_id": instance} not in document.get("problems", [])
    print("PASS cold transaction cleared the active boot problem and retained the last refusal", flush=True)


def upgraded_server(host, args, cleanup):
    """Activate the first release under the published baseline tools, then install the current ones."""
    shared.WORK.mkdir(mode=0o700, exist_ok=True)
    archive = shared.WORK / "feature.tar.gz"
    project, profile, topology, disks = feature_archive(args.archive, archive, shared.HOST_ID, confined=True, copies=3)
    shared.private_json(shared.WORK / "topology.json", {**topology.projection(), "sha256": topology.sha256})
    private = shared.bootstrap_secrets(disks)
    secret = secrets.token_urlsafe(32) + '"#;]雪'
    private.setdefault("configuration", {})["FOUNDRY_SERVICE_SECRET__RELAY_TEMPLATE_TOKEN"] = secret
    import runtime_config
    for key in runtime_config.service_secret_keys(topology):
        if key.startswith("FOUNDRY_SERVICE_SECRET__COPY__") and int(key.split("__")[-2]) <= 4:
            private["configuration"][key] = secrets.token_urlsafe(32)
    network.prepare_peer(host, cleanup.callback)
    original = host.run(["readlink", "/proc/self/ns/net"]).stdout.strip()
    peer = host.run(["ip", "netns", "exec", network.PEER, "readlink", "/proc/self/ns/net"]).stdout.strip()
    assert original and peer and original != peer, "Probe must run outside the host network namespace"
    network.prepare_firewall(host)
    claims = listeners.public_claims(parse_profile(profile, topology))
    assert firewall.observe(host, profile["instance_id"], claims, integrated=False).closed
    peer_reachable(host, opened=False)
    previous = args.baseline_tools or baseline_tools(shared.WORK / "v0.64.3-tools")
    shared.prepare(host, (project, profile), private, tools=previous, baseline=True)
    public_observation(host, topology, profile)
    activation = request(project, profile, archive=str(archive), archive_sha256=digest(archive), operation_id=str(uuid.uuid4()))
    review = action("release-plan", activation)
    assert review["ok"]
    _, entry = host.require_identity(project, profile)
    assert_declaration(host, entry, review["release"])
    activation["plan_token"] = review["plan_token"]
    result = action("activate", activation)
    assert result["ok"] and "release_retention" not in result
    apply_retention_tools(host, project, profile, previous)
    return project, profile, topology, secret, activation


def changes(host, args, cleanup):
    import admission
    import feature_lifecycle
    from feature_lifecycle import load
    project, profile, topology, secret, activation = upgraded_server(host, args, cleanup)
    assert_payload_inventory(project, profile, 1)
    _, entry = host.require_identity(project, profile)
    _, _, inventory, _ = load(host, entry)
    assert_public_listener_binding(inventory, profile)
    assert_confined_wildcard(host, inventory)
    accounts.check(host, inventory, entry)
    for unit in inventory.units.values():
        assert run(["systemctl", "is-active", unit]).stdout.strip() == "active"
    endpoint = assert_unix_binding(host, inventory, entry)
    # Hold the old inode open across restart so its replacement cannot reuse it.
    old_socket = os.open(endpoint.path, os.O_PATH | os.O_NOFOLLOW)
    cleanup.callback(os.close, old_socket)
    old_inode = os.fstat(old_socket).st_ino
    first_config = assert_secret_template(host, inventory, entry, secret)
    # The fixture loads both private and public bindings before HTTP readiness.
    assert services.wait_ready(host, inventory, inventory.identity("http"), time.monotonic() + 90)
    public_observation(host, topology, profile, inventory=inventory, opened=True)
    reported = json.loads(run([LAUNCHER, "report"], input=json.dumps(request(project, profile))).stdout)
    assert_listener_report(reported, entry)
    assert_shared_files(host, inventory, entry, reported)
    nginx_restart_while_serving(host, entry, inventory, coordinator_active=False)
    first = run(["systemctl", "show", inventory.units[inventory.identity("relay")], "-p", "InvocationID", "--value"]).stdout
    real_before = len(list((admission.AdmissionStore(host, profile["instance_id"]).durable / "operations").iterdir()))
    seeded = seed_operation_history(host, project, profile, entry)
    runtime_seed = seed_runtime_history(host, entry, inventory)
    run(["sh", "-c", OPEN_CONNECTION])
    assert action("restart", request(project, profile, operation_id=str(uuid.uuid4())))["ok"]
    run(["sh", "-c", OPEN_CONNECTION_HELD])
    earlier = {(e.address, e.port) for e in inventory.resolution.endpoints}
    _, entry = host.require_identity(project, profile)
    _, _, inventory, _ = load(host, entry)
    assert earlier.isdisjoint((e.address, e.port) for e in inventory.resolution.endpoints), \
        "A restart used an address that an old nginx worker can still reach"
    assert_history_compacted(host, project, profile, entry, seeded, activation["operation_id"], real_before)
    assert_runtime_history_compacted(host, project, profile, entry, inventory, runtime_seed)
    second = run(["systemctl", "show", inventory.units[inventory.identity("relay")], "-p", "InvocationID", "--value"]).stdout
    assert first.strip() and second.strip() and first != second
    assert services.wait_ready(host, inventory, inventory.identity("http"), time.monotonic() + 90)
    assert_public_listener_binding(inventory, profile)
    assert_confined_wildcard(host, inventory)
    assert assert_secret_template(host, inventory, entry, secret) != first_config, "Restart reused a prepared template"
    assert_unix_binding(host, inventory, entry)
    reported = json.loads(run([LAUNCHER, "report"], input=json.dumps(request(project, profile))).stdout)
    assert_shared_files(host, inventory, entry, reported)
    assert boot_report_instance(reported, profile["instance_id"])["boot"]["last_failure"] is None
    assert Path(endpoint.path).stat().st_ino != old_inode, "Restart did not replace the stale provider socket"
    public_observation(host, topology, profile, inventory=inventory, opened=True)
    assert_bounded_start_records(host, project, profile, inventory)
    # Recreate the cache state seen after reboot, then use the real boot owners.
    import feature_network
    import shared_directories
    feature_lifecycle.stop_units(host, inventory)
    shared_directories.discard(host, inventory.topology, profile["instance_id"],
                               entry["allocations"]["uid"], entry["allocations"]["gid"])
    cache = Path(inventory.specs[inventory.identity("http")].bindings.shared_directories[0].path)
    cache.parent.rmdir()
    feature_network.prepare_boot(host)
    boot, opener = services.admission_units(inventory.profile.instance_id)
    # A second start in one boot uses the same addresses again, so it does have to wait for that connection.
    assert run(["systemctl", "start", boot], check=False).returncode != 0
    assert boot_refusal(phase_identity(boot)["InvocationID"]) == "feature_runtime_refused: boot: network_old_workers"
    run(["sh", "-c", OPEN_CONNECTION_END])
    run(["systemctl", "start", boot])
    assert cache.is_mount(), "Boot did not prepare the cache before unit startup"
    for name in inventory.start_order(services.enabled_units(host, inventory.units)):
        host.run(["systemctl", "start", inventory.units[name]])
    run(["systemctl", "start", opener])
    nginx_restart_while_serving(host, entry, inventory, coordinator_active=True)
    reported = json.loads(run([LAUNCHER, "report"], input=json.dumps(request(project, profile))).stdout)
    assert_shared_files(host, inventory, entry, reported)
    failure = assert_refusal_reports(host, project, profile, reported)
    public_observation(host, topology, profile, inventory=inventory, opened=True)
    second = run(["systemctl", "show", inventory.units[inventory.identity("relay")], "-p", "InvocationID", "--value"]).stdout
    run(["sh", "-c", OPEN_CONNECTION])
    for operation in ("down", "up"):
        changed = action(operation, request(project, profile, confirm=True, operation_id=str(uuid.uuid4())))
        assert changed["maintenance"]["down"] is (operation == "down")
        for identity, unit in inventory.units.items():
            active = run(["systemctl", "is-active", unit], check=False).stdout.strip()
            assert active == ("inactive" if operation == "down" and identity.role == COPIES_ROLE else "active")
        assert run(["systemctl", "show", inventory.units[inventory.identity("relay")], "-p", "InvocationID", "--value"]).stdout == second
    public_observation(host, topology, profile, inventory=inventory, opened=True)
    profile, inventory, entry, last_deploy = numbered_count_changes(host, project, profile, inventory, entry, args.archive)
    run(["sh", "-c", OPEN_CONNECTION_HELD])
    run(["sh", "-c", OPEN_CONNECTION_END])
    assert_degraded_deploy(host, entry, last_deploy)
    launches, intents, unfinished, generation = runtime_seed[:4]
    store = admission.AdmissionStore(host, profile["instance_id"])
    remaining = store.runtime_resolutions(entry).launches
    assert_installed_resolutions(host, entry, inventory, remaining)
    assert set(launches).isdisjoint(remaining)
    assert not unfinished.exists() and not generation.exists()
    directory = host.paths.instance_config(entry["name"]) / "service-secret-intents"
    assert intents.isdisjoint(path.stem for path in directory.iterdir())
    assert_bounded_receipts(host, profile, inventory)
    held = inventory.identity(COPIES_ROLE, 1)
    feature_lifecycle.stop_units(host, inventory, {held})
    with single_copy_hold(host, entry, inventory, held):
        cold_transaction(host, entry, inventory, held=held)
    accounts.check(host, inventory, entry, returned=True)
    assert_cold_admission_reports(project, profile, failure)
    assert_stop(host, project, profile, topology, inventory)
    print("PASS host capabilities: package, artifact, admission, templates, private/public/Unix app bindings, verified wildcard confinement, a program that moves to its own account, back and again, shared files with reader EROFS and writer ENOSPC, disposable backup exclusion, stale-socket restart, public TCP via nginx stream, numbered copies 3->4->2->4->2->3->4->3 with consumers, retained secrets/state, copy operations, backup and rollback enablement, report, restart, 66 bounded real starts, maintenance continuity, an open connection to another site and stop closure")


def removal(host, args, cleanup):
    import feature_lifecycle
    import shared_directories
    from feature_lifecycle import load
    project, profile, topology, _, activation = upgraded_server(host, args, cleanup)
    _, entry = host.require_identity(project, profile)
    _, _, inventory, _ = load(host, entry)
    # Only a release that changes the number of copies keeps the unchanged roles running. After
    # these the relay still runs from the first release and the last copy from the second to last.
    copies = profile["placement"][COPIES_ROLE]
    run(["sh", "-c", OPEN_CONNECTION])
    for count in (copies - 1, copies + 1, copies):
        _, _, profile, inventory, entry = next_release(host, project, profile, inventory, entry, args.archive, count,
                                                       separate_account=True)
    accounts.check(host, inventory, entry)
    inventory, entry, check_paused_opener = assert_feature_release_removal(
        host, project, profile, inventory, entry, args.archive, activation)
    run(["sh", "-c", OPEN_CONNECTION_HELD])
    run(["sh", "-c", OPEN_CONNECTION_END])
    cold_transaction(host, entry, inventory, while_opener_paused=check_paused_opener)
    run(["sh", "-c", OPEN_CONNECTION])
    assert_stop(host, project, profile, topology, inventory)
    restarted = action("restart", request(project, profile, operation_id=str(uuid.uuid4())))
    assert restarted["ok"] and restarted["status"] == "healthy", restarted
    run(["sh", "-c", OPEN_CONNECTION_HELD])
    run(["sh", "-c", OPEN_CONNECTION_END])
    _, entry = host.require_identity(project, profile)
    store, selection, inventory, _ = load(host, entry)
    assert set(services.enabled_units(host, inventory.units)) == set(inventory.units)
    assert set(selection.enabled_roles) == set(unit_selection_names(inventory.units))
    assert host.load_state(entry)["status"] == "healthy"
    assert services.wait_ready_set(host, inventory, inventory.units, time.monotonic() + 90)
    store.require_cleanup_clear()
    assert_numbered_copies(host, inventory, entry, len(inventory.copies(COPIES_ROLE)))
    accounts.check(host, inventory, entry, returned=True)
    assert_bounded_receipts(host, profile, inventory)
    public_observation(host, topology, profile, inventory=inventory, opened=True)
    boot, _ = services.admission_units(profile["instance_id"])
    feature_lifecycle.stop_units(host, inventory)
    run(["systemctl", "restart", boot])
    cold_job_controls(host, entry, inventory, store, boot)
    assert_stop(host, project, profile, topology, inventory)
    # Use the same cleanup owner as release transitions after confirmed stop.
    shared_directories.discard(host, inventory.topology, profile["instance_id"],
                               entry["allocations"]["uid"], entry["allocations"]["gid"])
    assert not Path(inventory.specs[inventory.identity("http")].bindings.shared_directories[0].path).exists()
    print("PASS release removal beside held and continuing copies, restart from a stopped application and refused boot jobs")


SCENARIOS = {"changes": changes, "removal": removal}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scenario", choices=SCENARIOS)
    parser.add_argument("--archive", required=True, type=Path)
    parser.add_argument("--baseline-tools", type=Path)
    args = parser.parse_args()
    guard()
    host = Host()
    assert host.read_registry(missing=True) is None, "Feature scenario requires a fresh disposable host"
    with ExitStack() as cleanup:
        SCENARIOS[args.scenario](host, args, cleanup)


if __name__ == "__main__":
    main()
