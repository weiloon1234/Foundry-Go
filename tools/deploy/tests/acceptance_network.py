#!/usr/bin/env python3
"""Opt-in network scenarios for disposable Ubuntu containers.

NetworkPreviewAcceptance prepares UFW and peer networking in a fresh systemd
container and exercises real nginx stream. UFWObservationAcceptance is read-only.
NETWORK_HANDOFF.md contains the image/run commands and what each scenario does not prove.

The NetworkAcceptance scenarios need a prepared container, which no script in this
repository builds: /run/foundry-network-acceptance/{owned,case.json}, active
dual-family UFW (iptables-nft or iptables-legacy), the stream module, an owned SAN certificate and
the feature HTTP gate. case.json maps test method names to frozen
topology/profile/old/candidate documents, entry, permitted_namespace and
denied_namespace. Each case reserves fresh backend addresses. Both namespaces
have independent IPv4/IPv6 routes to the explicit profile addresses. No provider
access or DNS writes occur in any scenario. Package installation belongs to the
container image. Only the preview scenario performs container firewall setup.

FOUNDRY_DISPOSABLE_HOST=1 FOUNDRY_NETWORK_ACCEPTANCE=1 FOUNDRY_ACCEPTANCE_SYNTHETIC_CERT=1 \\
    python3 acceptance_network.py
"""
import hashlib
import json
import select
import time
import os
from pathlib import Path
from dataclasses import replace
import copy
import socket
import subprocess
import sys
import threading
import unittest
import uuid

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
import certificates
import contracts as c
import edge
import firewall
import listeners
import report
import topology as t
from host import Host

WORK = Path("/run/foundry-network-acceptance")
PROBE = """
import socket, ssl, sys
context = ssl.create_default_context()
with socket.create_connection((sys.argv[1], int(sys.argv[2])), timeout=2) as raw:
    with context.wrap_socket(raw, server_hostname=sys.argv[3]) as stream:
        stream.settimeout(3)
        for line in sys.stdin:
            stream.sendall(line.encode())
            value = stream.recv(256)
            if not value:
                sys.exit(3)
            print(value.decode().strip(), flush=True)
"""


class EchoBackend:
    def __init__(self, endpoint, label):
        self.label, self.connections = label, []
        self.stop_event = threading.Event()
        self.socket = socket.socket(socket.AF_INET6 if ":" in endpoint.address else socket.AF_INET)
        self.socket.bind((endpoint.address, endpoint.port))
        self.socket.listen(16)
        self.socket.settimeout(0.1)
        self.threads = []
        self.thread = threading.Thread(target=self.accept)
        self.thread.start()

    def accept(self):
        while not self.stop_event.is_set():
            try:
                connection, _ = self.socket.accept()
            except socket.timeout:
                continue
            except OSError:
                break
            self.connections.append(connection)
            thread = threading.Thread(target=self.serve, args=(connection,))
            self.threads.append(thread)
            thread.start()

    def serve(self, connection):
        with connection:
            connection.settimeout(0.1)
            while not self.stop_event.is_set():
                try:
                    value = connection.recv(256)
                    if not value:
                        return
                    connection.sendall(value if self.label is None else self.label.encode() + b"\n")
                except socket.timeout:
                    continue
                except OSError:
                    return

    def close(self):
        if self.stop_event.is_set():
            return
        self.stop_event.set()
        self.socket.close()
        self.thread.join(5)
        for connection in self.connections:
            try:
                connection.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
        for thread in self.threads:
            thread.join(5)
        if self.thread.is_alive() or any(t.is_alive() for t in self.threads):
            raise RuntimeError("Test-owned backend did not exit")


class ProxyBackend(EchoBackend):
    """Fixture receiver: report the exact bounded v1 header nginx sent."""
    def serve(self, connection):
        with connection:
            connection.settimeout(2)
            try:
                with connection.makefile("rb") as reader:
                    header = reader.readline(108)
                    if not header.startswith(b"PROXY ") or not header.endswith(b"\r\n"):
                        return
                    payload = reader.readline(256)
                    if payload != b"peer\n":
                        return
                    result = {"header": header.decode("ascii").strip().split(),
                              "peer": list(connection.getpeername()[:2]), "payload": payload.decode("ascii")}
                    connection.sendall(json.dumps(result).encode() + b"\n")
            except (OSError, UnicodeError):
                return


@unittest.skipUnless(os.environ.get("FOUNDRY_UFW_OBSERVATION_ACCEPTANCE") == "1", "Live UFW observation is opt-in")
class UFWObservationAcceptance(unittest.TestCase):
    """Read-only observation of the enabled UFW layout in a disposable container.

    The command in NETWORK_HANDOFF.md prepares packages, UFW and fixture addresses.
    This scenario requires neither systemd nor the case.json/HTTP/TLS setup.
    """
    def test_enabled_ubuntu_ufw_is_closed_before_adoption(self):
        self.assertEqual(os.environ.get("FOUNDRY_DISPOSABLE_HOST"), "1")
        self.assertEqual(os.geteuid(), 0)
        self.assertTrue(Path("/.dockerenv").is_file())
        host = Host()
        status = host.run(["ufw", "status", "verbose"], timeout=5).stdout
        self.assertIn("Logging: on (low)", status)
        for name in ("before.init", "after.init"):
            self.assertEqual(Path("/etc/ufw", name).stat().st_mode & 0o777, 0o640)
        for family, binary in ((4, "iptables-save"), (6, "ip6tables-save")):
            rules, _ = firewall.parse_rules(host.run([binary], timeout=5).stdout)
            namespace = "ufw6" if family == 6 else "ufw"
            allows = {firewall._argument(rule, "--dport") for rule in rules[namespace + "-user-input"]
                      if firewall._argument(rule, "-j") == "ACCEPT"}
            self.assertEqual(allows, {"22", "80", "443"})
        instance_id = str(uuid.uuid4())
        claims = tuple(listeners.ListenerClaim(instance_id, "relay", "ingress", 1,
                       listeners.SocketIdentity("tcp", family, address, 8554), "nginx")
                       for family, address in ((4, "203.0.113.10"), (6, "2001:db8::10")))
        paths = (*firewall.FILES, *firewall.RELOAD_FILES, "/etc/ufw/before.init", "/etc/ufw/after.init")
        before = {name: (Path(name).read_bytes(), Path(name).stat().st_mode) for name in paths}
        observation = firewall.observe(host, instance_id, claims, integrated=False)
        self.assertTrue(observation.closed)
        self.assertEqual(set(observation.sockets), {claim.socket for claim in claims})
        self.assertEqual(before, {name: (Path(name).read_bytes(), Path(name).stat().st_mode) for name in paths})


@unittest.skipUnless(os.environ.get("FOUNDRY_NETWORK_ACCEPTANCE") == "1", "M6 disposable network harness is opt-in")
class NetworkAcceptance(unittest.TestCase):
    def setUp(self):
        self.assertEqual(os.environ.get("FOUNDRY_DISPOSABLE_HOST"), "1")
        self.assertEqual(os.geteuid(), 0)
        self.assertTrue(Path("/.dockerenv").is_file())
        self.assertEqual(c.check_path(WORK / "owned", "file").read_text(), "disposable network acceptance fixture\n")
        self.case = c.read_json(c.check_path(WORK / "case.json", "file"))[self._testMethodName]
        self.topology = t.parse_topology(self.case["topology"])
        self.profile = t.parse_profile(self.case["profile"], self.topology)
        self.assertTrue(self.case["profile"]["environment"].startswith("acceptance"))
        self.assertEqual(self.case["profile"]["runtime_environment"], "testing")
        self.assertTrue(all(b.hostname.endswith(".acceptance.invalid") for _, b in self.profile.listeners))
        self.old = c.RuntimeResolution.parse(self.case["old"])
        self.candidate = c.RuntimeResolution.parse(self.case["candidate"])
        self.entry = self.case["entry"]
        self.assertEqual(self.entry["profile"]["instance_id"], self.profile.instance_id)
        self.host = Host()
        self.claims = listeners.public_claims(self.profile)
        self.assertEqual({claim.socket.family for claim in self.claims}, {4, 6})
        self.name, self.binding = self.profile.listeners[0]
        self.role, self.listener = self.name.split(".")
        self.lock = self.host.lock("host")
        self.lock.__enter__()
        self.addCleanup(self.lock.__exit__, None, None, None)
        self.instance_lock = self.host.lock(self.profile.instance_id)
        self.instance_lock.__enter__()
        self.addCleanup(self.instance_lock.__exit__, None, None, None)
        self.addCleanup(self.close_ingress)

    def close_ingress(self):
        firewall.withdraw(self.host, self.profile.instance_id, self.claims)
        edge.withdraw(self.host, self.profile.instance_id, (self.role,))

    def backend(self, resolution, label):
        endpoint = next(e for e in resolution.endpoints if (e.role, e.listener) == (self.role, self.listener))
        result = EchoBackend(endpoint, label)
        self.addCleanup(result.close)
        return result

    def expose(self, resolution):
        closed = firewall.observe(self.host, self.profile.instance_id, self.claims)
        edge.open_runtime(self.host, self.profile, resolution, self.entry["certificate"]["lineage"],
                          (self.role,), topology=self.topology, authorize=lambda: True)
        return firewall.open_runtime(self.host, self.profile.instance_id, self.claims, self.profile.listeners,
                                     closed_sha256=closed.sha256, authorize=lambda: True)

    def probe(self, address, *, permitted=True):
        namespace = self.case["permitted_namespace" if permitted else "denied_namespace"]
        return subprocess.run(["ip", "netns", "exec", namespace, "python3", "-I", "-c", PROBE,
                               address, str(self.binding.ports[0]), self.binding.hostname],
                              input="ping\n", text=True, capture_output=True, timeout=8)

    def test_dual_family_denial_opening_denied_sources_and_reload_closure(self):
        self.close_ingress()
        self.backend(self.candidate, "candidate")
        for address in self.binding.public_addresses:
            self.assertNotEqual(self.probe(address).returncode, 0)
        self.expose(self.candidate)
        for address in self.binding.public_addresses:
            allowed = self.probe(address)
            self.assertEqual(allowed.returncode, 0, "Permitted independent-vantage TLS probe failed")
            self.assertEqual(allowed.stdout.strip(), "candidate")
            self.assertNotEqual(self.probe(address, permitted=False).returncode, 0)
        self.host.run(["ufw", "reload"])
        self.assertTrue(firewall.observe(self.host, self.profile.instance_id, self.claims).closed)
        for address in self.binding.public_addresses:
            self.assertNotEqual(self.probe(address).returncode, 0)

    def test_old_nginx_session_survives_withdrawal_but_cannot_reach_fresh_backend(self):
        self.close_ingress()
        old = self.backend(self.old, "old")
        self.expose(self.old)
        address = self.binding.public_addresses[0]
        process = subprocess.Popen(["ip", "netns", "exec", self.case["permitted_namespace"], "python3", "-I", "-c", PROBE,
                                    address, str(self.binding.ports[0]), self.binding.hostname],
                                   stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        def cleanup():
            process.kill()
            process.wait(timeout=5)
            process.stdin.close()
            process.stdout.close()
        self.addCleanup(cleanup)
        def exchange():
            import select
            process.stdin.write("ping\n")
            process.stdin.flush()
            self.assertTrue(select.select([process.stdout], [], [], 5)[0], "Old-session probe timed out")
            return process.stdout.readline().strip()
        self.assertEqual(exchange(), "old")
        self.close_ingress()
        # Graceful reload did not prove application admission closed.
        self.assertEqual(exchange(), "old")
        references = edge.retained_references(self.host, self.profile.instance_id)
        candidate = [e for e in self.candidate.endpoints if e.role == self.role]
        self.assertFalse({(e.address, e.port) for e in candidate} & {(e.address, e.port) for e in references})
        old.close()
        self.backend(self.candidate, "candidate")
        self.expose(self.candidate)
        self.assertEqual(self.probe(address).stdout.strip(), "candidate")
        # An old peer has ended, never resumed against the candidate allocation.
        try:
            process.stdin.write("ping\n")
            process.stdin.flush()
        except BrokenPipeError:
            pass
        process.wait(timeout=5)
        self.assertNotEqual(process.returncode, 0)

    def test_effective_synthetic_certificate_renewal_and_closed_projection(self):
        self.assertEqual(os.environ.get("FOUNDRY_ACCEPTANCE_SYNTHETIC_CERT"), "1")
        self.close_ingress()
        self.backend(self.candidate, "candidate")
        self.expose(self.candidate)
        certificates._synthetic_issue(self.host, self.entry)
        self.assertEqual(certificates.verify_network_consumers(self.host, self.entry)["state"], "effective")
        self.close_ingress()
        certificates._synthetic_issue(self.host, self.entry)
        for address in self.binding.public_addresses:
            self.assertNotEqual(self.probe(address).returncode, 0)

PREVIEW = WORK / "preview"
PEER = "fdy-preview-peer"
ADDRESSES = ("203.0.113.10", "2001:db8:42::10")
PEER_ADDRESSES = ("203.0.113.20", "2001:db8:42::20")
PREVIEW_PROBE = r'''
import socket, ssl, sys
address, port, mode, hostname, certificate = sys.argv[1:]
raw = socket.create_connection((address, int(port)), timeout=2)
stream = ssl.create_default_context(cafile=certificate).wrap_socket(raw, server_hostname=hostname) if mode == "edge" else raw
with stream:
    stream.settimeout(3)
    print("READY", flush=True)
    with stream.makefile("rb") as reader:
        for line in sys.stdin.buffer:
            try:
                stream.sendall(line)
                result = reader.readline(4096)
            except (BrokenPipeError, ConnectionResetError, ssl.SSLEOFError):
                sys.exit(3)
            if not result:
                sys.exit(3)
            sys.stdout.buffer.write(result)
            sys.stdout.buffer.flush()
'''


PROXY_PEER_PROBE = r'''
import json, socket, ssl, sys
address, port, mode, hostname, certificate = sys.argv[1:]
raw = socket.create_connection((address, int(port)), timeout=2)
source = list(raw.getsockname()[:2])
stream = ssl.create_default_context(cafile=certificate).wrap_socket(raw, server_hostname=hostname) if mode == "edge" else raw
with stream:
    stream.settimeout(3)
    stream.sendall(b"peer\n")
    with stream.makefile("rb") as reader:
        observed = json.loads(reader.readline(4096))
    print(json.dumps({"source": source, "observed": observed}))
'''


def preview_documents(mode, instance_id, *, selective=False, proxy_protocol=False):
    """Fixture declarations only: no release, admission or lifecycle implementation."""
    topology = t.parse_topology({"schema": 2, "roles": [
        {"name": "http", "kind": "builtin"},
        {"name": "relay", "kind": "executable", "executable": {"application": "echo"},
         "listeners": {"ingress": {"transport": "tcp", "bind": "public", "tls": mode, "authentication": True}},
         "readiness": {"kind": "tcp", "listener": "ingress"},
         "restart": {"policy": "on-failure", "delay_seconds": 1, "burst": 3},
         "limits": {"memory_bytes": 67108864, "cpu_percent": 100, "tasks": 64},
         "state": {"kind": "disposable"}}],
        "application_executables": {"echo": {"go_package": "./cmd/echo"}}})
    if proxy_protocol:
        raw = topology.projection()
        relay = raw["roles"][1]
        relay["listeners"]["ingress"]["proxy_protocol"] = "v1"
        relay["listeners"]["health"] = {"transport": "tcp", "bind": "loopback"}
        relay["readiness"]["listener"] = "health"
        topology = t.parse_topology(raw)
    profile = t.parse_profile({"schema": 3, "environment": "acceptance", "runtime_environment": "testing",
        "instance_id": instance_id, "host": {"address": "preview.acceptance.invalid", "port": 22, "host_id": instance_id},
        "domain": "preview.acceptance.invalid", "certbot_email": "ops@acceptance.invalid", "architecture": "amd64",
        "public_env": {}, "retention": {"server_releases": 1, "local_releases": 1, "pre_migration_dumps": 1},
        "edge_origin_lockdown": False, "placement": {"http": 1, "relay": 1},
        "listeners": {"relay.ingress": {"ports": [8554], "source_cidrs": [PEER_ADDRESSES[0] + "/32", PEER_ADDRESSES[1] + "/128"],
            "dns": {"mode": "external", "hostname": "preview.acceptance.invalid", "public_addresses": list(ADDRESSES), "proxied": False}}}}, topology)
    if selective:
        raw, placed = topology.projection(), profile.projection()
        auxiliary = copy.deepcopy(raw["roles"][1])
        auxiliary["name"] = "auxiliary"
        raw["roles"].append(auxiliary)
        placed["placement"]["auxiliary"] = 1
        placed["listeners"]["auxiliary.ingress"] = copy.deepcopy(placed["listeners"]["relay.ingress"])
        placed["listeners"]["auxiliary.ingress"]["ports"] = [8555]
        topology = t.parse_topology(raw)
        profile = t.parse_profile(placed, topology)
    return topology, profile


def preview_resolution(topology, profile, endpoints):
    identity = str(uuid.uuid4())
    digest = c.canonical_digest({"fixture": "network preview", "topology": topology.sha256})
    value = {"schema": 1, "id": identity, "deployment_sha256": digest, "private_revision": 1,
        "roles": [name for name, count in profile.placement if count], "endpoints": [dict(role=e.role, listener=e.listener, address=e.address, port=e.port) for e in endpoints],
        "environments": [{"role": role, "path": f"runtime/{identity}/{role}/app.env", "sha256": digest} for role, count in profile.placement if count],
        "bindings_sha256": digest, "readiness_sha256": digest, "nginx_sha256": digest}
    resolution = c.RuntimeResolution.parse(value)
    value["nginx_sha256"] = c.canonical_digest(edge.stream_projection(profile, resolution, "preview.acceptance.invalid", topology=topology))
    return c.RuntimeResolution.parse(value)


def prepare_peer(host, add_cleanup):
    """Create the disposable dual-family peer used by the preview scenarios."""
    host.run(["ip", "netns", "add", PEER])
    add_cleanup(host.run, ["ip", "netns", "delete", PEER])
    host.run(["ip", "link", "add", "fdy-host", "type", "veth", "peer", "name", "fdy-peer"])
    host.run(["ip", "link", "set", "fdy-peer", "netns", PEER])
    host.run(["ip", "link", "set", "fdy-host", "up"])
    host.run(["ip", "-n", PEER, "link", "set", "lo", "up"])
    host.run(["ip", "-n", PEER, "link", "set", "fdy-peer", "up"])
    for index, family in enumerate((4, 6)):
        prefix = "/24" if family == 4 else "/64"
        options = [] if family == 4 else ["nodad"]
        host.run(["ip", "-" + str(family), "addr", "add", ADDRESSES[index] + prefix, "dev", "fdy-host", *options])
        host.run(["ip", "-n", PEER, "-" + str(family), "addr", "add", PEER_ADDRESSES[index] + prefix, "dev", "fdy-peer", *options])


def prepare_firewall(host):
    """Prepare real default-deny UFW in an explicitly disposable container."""
    host.run(["ufw", "default", "deny", "incoming"])
    for port in (22, 80, 443):
        host.run(["ufw", "allow", str(port) + "/tcp"])
    host.run(["ufw", "logging", "low"])
    host.run(["ufw", "--force", "enable"], timeout=30)


@unittest.skipUnless(os.environ.get("FOUNDRY_NETWORK_PREVIEW") == "1", "Live network preview is opt-in")
class NetworkPreviewAcceptance(unittest.TestCase):
    """Real kernel/nginx tests. Fixture authority is not lifecycle admission proof."""
    @classmethod
    def setUpClass(cls):
        c.require(os.environ.get("FOUNDRY_DISPOSABLE_HOST") == "1" and os.geteuid() == 0
                  and Path("/.dockerenv").is_file() and Path("/run/systemd/private").exists(),
                  "acceptance_forbidden", "Use a fresh privileged systemd test container.")
        c.require(not PREVIEW.exists(), "acceptance_forbidden", "Use a fresh container for each preview run.")
        PREVIEW.mkdir(parents=True, mode=0o700)
        cls.host = Host()
        cls.host.run(["systemctl", "start", "nginx"], timeout=30)
        prepare_peer(cls.host, cls.addClassCleanup)
        prepare_firewall(cls.host)
        edge.install_stream_include(cls.host, reviewed_nginx_sha256=hashlib.sha256(Path("/etc/nginx/nginx.conf").read_bytes()).hexdigest())
        cls.lineage = "preview.acceptance.invalid"
        cls.certificate = Path(certificates.CONFIG_DIR) / "live" / cls.lineage / "fullchain.pem"
        cls.certificate.parent.mkdir(parents=True, mode=0o700)
        cls.host.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                      "-subj", "/CN=" + cls.lineage, "-addext", "subjectAltName=DNS:" + cls.lineage,
                      "-keyout", str(cls.certificate.parent / "privkey.pem"), "-out", str(cls.certificate)], timeout=30)
        (cls.certificate.parent / "privkey.pem").chmod(0o600)

    def setUp(self):
        self.instance_id = str(uuid.uuid4())
        self.mode = "edge" if self._testMethodName.endswith("tls") else "none"
        self.proxy_protocol = "proxy_protocol" in self._testMethodName
        self.topology, self.profile = preview_documents(self.mode, self.instance_id,
            selective="selective" in self._testMethodName, proxy_protocol=self.proxy_protocol)
        self.claims = listeners.public_claims(self.profile)
        self.backends, self.probes = [], []
        self.selected = None
        self.addCleanup(self.cleanup_instance)
        self.http_site = Path("/etc/nginx/conf.d/preview-" + self.instance_id + ".conf")
        self.host.owned_write(self.http_site, edge.gate_http(self.instance_id,
                              "server {\n    listen 127.0.0.1:8080;\n    location / { return 503; }\n}\n"))
        before = firewall.observe(self.host, self.instance_id, self.claims, integrated=False)
        firewall.install_closed(self.host, self.instance_id, self.claims, reviewed_sha256=before.sha256)
        edge.withdraw(self.host, self.instance_id, tuple(name for name, count in self.profile.placement if count and name != "http"))
        self.old = self.allocate()
        self.candidate = self.allocate(reserved=self.old.endpoints)

    def cleanup_instance(self):
        for process in self.probes:
            if process.poll() is None:
                process.kill()
            process.wait(timeout=5)
            process.stdin.close()
            process.stdout.close()
        for backend in self.backends:
            backend.close()
        firewall.withdraw(self.host, self.instance_id, self.claims)
        self.host.run(["systemctl", "start", "nginx"], timeout=30)
        edge.withdraw(self.host, self.instance_id, tuple(name for name, count in self.profile.placement if count and name != "http"))
        if hasattr(self, "http_site"):
            self.http_site.unlink(missing_ok=True)
            self.host.run(["nginx", "-t", "-q"])
            self.host.run(["systemctl", "reload", "nginx"])

    def allocate(self, reserved=()):
        references = edge.retain_global_references(self.host)
        reserved_claims = tuple(listeners.ListenerClaim(self.instance_id, e.role, e.listener, 1,
                               listeners.SocketIdentity("tcp", 4, e.address, e.port), "application") for e in reserved)
        endpoints = listeners.allocate_private(self.instance_id, listeners.private_listeners(self.topology, self.profile),
                     reserved_claims, (*listeners.observe_sockets(self.host), *(listeners.ObservedSocket(s, ()) for s in references)))
        return preview_resolution(self.topology, self.profile, endpoints)

    def backend(self, resolution, role="relay"):
        endpoint = next(e for e in resolution.endpoints if e.role == role and e.listener == "ingress")
        backend = (ProxyBackend if self.proxy_protocol else EchoBackend)(endpoint, None)
        self.backends.append(backend)
        if self.proxy_protocol:
            health = next(e for e in resolution.endpoints if e.role == role and e.listener == "health")
            self.backends.append(EchoBackend(health, None))
        return backend

    def authority(self, resolution):
        # This proves only fixture health, never admission or a start permit.
        readiness = next(role.readiness for role in self.topology.roles if role.common.name == "relay")
        endpoint = next(e for e in resolution.endpoints if e.role == "relay" and e.listener == readiness.listener)
        with socket.create_connection((endpoint.address, endpoint.port), timeout=2) as stream:
            stream.settimeout(2)
            stream.sendall(b"fixture-health\n")
            with stream.makefile("rb") as reader:
                return reader.readline(256) == b"fixture-health\n"

    def expose(self, resolution):
        closed = firewall.observe(self.host, self.instance_id, self.claims)
        edge.open_runtime(self.host, self.profile, resolution, self.lineage, ("relay",), topology=self.topology,
                          authorize=lambda: self.authority(resolution))
        self.assertTrue({claim.socket for claim in self.claims} <= {s.socket for s in listeners.observe_sockets(self.host)})
        self.reachable(False)  # nginx is now listening; UFW must still deny new TCP.
        # These peer SYNs increment real counters and populate route caches.
        self.assertEqual(closed.sha256, firewall.observe(self.host, self.instance_id, self.claims).sha256,
                         "Traffic changed the closed policy digest")
        opened = firewall.open_runtime(self.host, self.instance_id, self.claims, self.profile.listeners,
                                       closed_sha256=closed.sha256, authorize=lambda: self.authority(resolution))
        self.selected = resolution
        return opened

    def probe_command(self, address, *, tcp_only=False):
        return ["ip", "netns", "exec", PEER, "python3", "-I", "-c", PREVIEW_PROBE,
                address, "8554", "none" if tcp_only else self.mode, self.lineage, str(self.certificate)]

    def reachable(self, expected):
        for address in ADDRESSES:
            response = self.host.run(self.probe_command(address, tcp_only=not expected), input="preview-" + self.instance_id + "\n", timeout=8, check=False)
            if expected:
                self.assertEqual(response.returncode, 0, response.stderr)
                self.assertEqual(response.stdout, "READY\npreview-" + self.instance_id + "\n")
            else:
                # Require connection failure, not a successful TCP session with wrong bytes.
                self.assertNotEqual(response.returncode, 0)
                self.assertNotIn("READY", response.stdout)

    def closed_evidence(self):
        retained_http = self.http_site.read_bytes()
        fw = firewall.withdraw(self.host, self.instance_id, self.claims)
        ng = edge.withdraw(self.host, self.instance_id, tuple(name for name, count in self.profile.placement if count and name != "http"))
        self.assertEqual(self.http_site.read_bytes(), retained_http)
        old = self.selected or self.old
        candidate = self.candidate if old.id == self.old.id else self.allocate(reserved=old.endpoints)
        evidence = listeners.ingress_evidence(str(uuid.uuid4()), firewall.boot_id(self.host), old, candidate,
                    (c.UnitIdentity(self.instance_id, "relay", 1),),
                    c.canonical_digest({"retained_fixture_http_gate_sha256": hashlib.sha256(retained_http).hexdigest()}),
                    fw, ng, claims=self.claims)
        self.assertEqual(evidence.stage, c.ClosureStage.INGRESS_WITHDRAWN)
        self.assertIsNone(evidence.backend_exit_sha256)
        self.assertIsNone(evidence.old_reference_isolation_sha256)
        self.host.owned_write(PREVIEW / (self._testMethodName + "-ingress.json"), json.dumps(c.record_document(evidence), sort_keys=True) + "\n")
        return evidence

    def opening_case(self):
        self.reachable(False)
        # Closed policy is proved before the echo backend starts.
        self.assertTrue(firewall.observe(self.host, self.instance_id, self.claims).closed)
        self.backend(self.candidate)
        self.assertFalse(self.expose(self.candidate).closed)
        self.reachable(True)
        self.closed_evidence()
        self.reachable(False)

    def test_default_deny_open_and_withdraw_plain(self):
        self.opening_case()

    def test_default_deny_open_and_withdraw_tls(self):
        self.opening_case()

    def proxy_protocol_case(self):
        self.reachable(False)
        self.backend(self.candidate)
        self.assertTrue(self.authority(self.candidate))
        self.assertFalse(self.expose(self.candidate).closed)
        for family, address, peer in zip(("TCP4", "TCP6"), ADDRESSES, PEER_ADDRESSES):
            response = self.host.run(["ip", "netns", "exec", PEER, "python3", "-I", "-c", PROXY_PEER_PROBE,
                address, "8554", self.mode, self.lineage, str(self.certificate)], timeout=8)
            result = json.loads(response.stdout)
            self.assertEqual(result["source"][0], peer)
            self.assertEqual(result["observed"]["header"],
                ["PROXY", family, peer, address, str(result["source"][1]), "8554"])
            self.assertEqual(result["observed"]["peer"][0], "127.0.0.1")
            self.assertEqual(result["observed"]["payload"], "peer\n")
        self.closed_evidence()
        self.reachable(False)

    def test_proxy_protocol_real_client_plain(self):
        self.proxy_protocol_case()

    def test_proxy_protocol_real_client_tls(self):
        self.proxy_protocol_case()

    def test_selective_withdrawal_preserves_live_service_and_exposure(self):
        self.backend(self.old)
        auxiliary = self.backend(self.old, "auxiliary")
        closed = firewall.observe(self.host, self.instance_id, self.claims)
        edge.open_runtime(self.host, self.profile, self.old, self.lineage, ("relay", "auxiliary"),
                          topology=self.topology, authorize=lambda: True)
        firewall.open_runtime(self.host, self.instance_id, self.claims, self.profile.listeners,
                              closed_sha256=closed.sha256, authorize=lambda: True)
        process = subprocess.Popen(self.probe_command(ADDRESSES[0]), stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                   stderr=subprocess.DEVNULL, text=True, bufsize=1)
        self.probes.append(process)
        def exchange(message):
            process.stdin.write(message + "\n")
            process.stdin.flush()
            self.assertTrue(select.select([process.stdout], [], [], 5)[0])
            self.assertEqual(process.stdout.readline(), message + "\n")
        self.assertTrue(select.select([process.stdout], [], [], 5)[0])
        self.assertEqual(process.stdout.readline(), "READY\n")
        exchange("before-selective-withdrawal")
        retained = tuple(c for c in self.claims if c.role == "relay")
        affected = tuple(c for c in self.claims if c.role == "auxiliary")
        root = self.host.paths.p(edge.RUNTIME + "/" + self.instance_id)
        route = root / "stream-relay.ingress.conf"
        before = route.read_bytes()
        fw = firewall.withdraw(self.host, self.instance_id, affected, retained_claims=retained, bindings=self.profile.listeners)
        ng = edge.withdraw(self.host, self.instance_id, ("auxiliary",))
        self.assertEqual(route.read_bytes(), before)
        exchange("after-selective-withdrawal")
        self.reachable(True)
        for address in ADDRESSES:
            command = self.probe_command(address, tcp_only=True)
            command[command.index("8554")] = "8555"
            result = self.host.run(command, input="closed\n", timeout=8, check=False)
            self.assertNotIn("READY", result.stdout)
        candidate = replace(self.candidate, endpoints=tuple(e for e in self.old.endpoints if e.role != "auxiliary") +
                            tuple(e for e in self.candidate.endpoints if e.role == "auxiliary"))
        evidence = listeners.ingress_evidence(str(uuid.uuid4()), firewall.boot_id(self.host), self.old, candidate,
                    (c.UnitIdentity(self.instance_id, "auxiliary", 1),), hashlib.sha256(before).hexdigest(), fw, ng, claims=affected)
        self.assertEqual({u.role for u in evidence.units}, {"auxiliary"})
        self.assertEqual({e.role for e in evidence.endpoints}, {"auxiliary"})
        self.assertEqual(evidence.stage, c.ClosureStage.INGRESS_WITHDRAWN)
        with self.assertRaises(c.DeployError):
            listeners.complete_closure(evidence, candidate, backend_exit_sha256=None,
                                       reserved=candidate.endpoints, old_references=edge.upstream_references(self.host))
        auxiliary.close()
        exchange("after-affected-backend-exit")
        self.backend(candidate, "auxiliary")
        closed = firewall.observe(self.host, self.instance_id, affected, retained_claims=retained, bindings=self.profile.listeners)
        edge.open_runtime(self.host, self.profile, candidate, self.lineage, ("auxiliary",), topology=self.topology, authorize=lambda: True)
        firewall.open_runtime(self.host, self.instance_id, affected, self.profile.listeners,
                              closed_sha256=closed.sha256, authorize=lambda: True, retained_claims=retained)
        self.assertEqual(route.read_bytes(), before)
        exchange("after-selective-opening")
        self.reachable(True)

    def test_selective_withdrawal_tls(self):
        self.test_selective_withdrawal_preserves_live_service_and_exposure()

    def test_stale_session_is_ingress_withdrawn_not_application_closed(self):
        old = self.backend(self.old)
        self.expose(self.old)
        process = subprocess.Popen(self.probe_command(ADDRESSES[0]), stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                   stderr=subprocess.DEVNULL, text=True, bufsize=1)
        self.probes.append(process)
        def read_line():
            self.assertTrue(select.select([process.stdout], [], [], 5)[0], "Established peer stalled")
            return process.stdout.readline()
        self.assertEqual(read_line(), "READY\n")
        process.stdin.write("old-session\n")
        process.stdin.flush()
        self.assertEqual(read_line(), "old-session\n")
        evidence = self.closed_evidence()
        self.reachable(False)
        process.stdin.write("still-old\n")
        process.stdin.flush()
        self.assertEqual(read_line(), "still-old\n")
        references = (*edge.retain_global_references(self.host), *edge.retained_references(self.host, self.instance_id))
        self.assertFalse({(e.address, e.port) for e in self.candidate.endpoints} & {(e.address, e.port) for e in references})
        with self.assertRaises(c.DeployError):
            listeners.complete_closure(evidence, self.candidate, backend_exit_sha256=None,
                                       reserved=self.candidate.endpoints, old_references=references)
        old.close()
        # The helper is waiting on stdin, not the network. Make it read the
        # terminated session instead of mistaking its idle stdin wait for life.
        process.stdin.write("after-backend-exit\n")
        process.stdin.flush()
        process.wait(timeout=5)
        self.assertEqual(process.returncode, 3)
        # Network-only fixture restart; no fabricated application-admission record.
        self.backend(self.candidate)
        self.expose(self.candidate)
        self.reachable(True)

    def test_stale_session_tls(self):
        self.test_stale_session_is_ingress_withdrawn_not_application_closed()

    def test_boot_cleanup_primitives_close_then_reopen(self):
        old = self.backend(self.old)
        self.expose(self.old)
        self.reachable(True)
        boot = firewall.boot_id(self.host)
        route, = (Path(edge.RUNTIME) / self.instance_id).glob("stream-*.conf")
        incomplete = "".join(line for line in route.read_text().splitlines(True) if "listen " not in line)
        edge.withdraw(self.host, self.instance_id, ("relay",))
        self.host.run(["systemctl", "stop", "nginx"], timeout=30)
        old.close()
        self.host.owned_write(route, incomplete)
        self.host.run(["ufw", "reload"], timeout=30)  # Flush runtime allows via normal persistent restoration.
        edge.prepare_boot(self.host, self.instance_id)
        self.assertEqual(route.read_text(), incomplete)
        # This fixture deliberately planted invalid same-boot input. Withdraw it before starting nginx.
        route.unlink()
        self.assertEqual(firewall.boot_id(self.host), boot)  # No fake reboot identity or retired reservations.
        self.assertTrue(edge.retained_references(self.host, self.instance_id))
        self.host.run(["systemctl", "start", "nginx"], timeout=30)
        self.assertTrue(firewall.observe(self.host, self.instance_id, self.claims).closed)
        self.assertTrue(edge.observe_projection(self.host, self.instance_id, ("relay",)).closed)
        self.reachable(False)
        self.backend(self.candidate)
        self.expose(self.candidate)
        self.reachable(True)

    def test_boot_cleanup_tls(self):
        self.test_boot_cleanup_primitives_close_then_reopen()

    def test_report_scopes_owner_and_flags_undeclared_listener(self):
        self.backend(self.candidate)
        self.expose(self.candidate)
        foreign = EchoBackend(c.AllocatedEndpoint("fixture", "unexpected", ADDRESSES[0], 18555, 1), None)
        self.backends.append(foreign)
        registry = {"instances": {self.instance_id: {"profile": self.profile.projection(),
                    "topology": {**self.topology.projection(), "sha256": self.topology.sha256}}}}
        inventory = report.claim_inventory(registry)
        self.assertEqual({claim.instance_id for claim in inventory}, {self.instance_id})
        dns = c.DNSObservation(self.lineage, ADDRESSES, c.now(), "fixture-addresses-not-dns-proof")
        def observe(closure=None):
            return report.declared_network(self.host, self.profile, topology=self.topology, entry={}, resolution=self.candidate,
                                           closure=closure, dns_observations=(dns,), host_claims=inventory)
        value = observe()
        self.assertEqual({v["port"] for v in value["listeners"]}, {8554})
        self.assertTrue(all(v["expected_owner"] == "nginx" for v in value["listeners"]))
        self.assertFalse(any(v["code"] in ("listener_owner_unverified", "nginx_projection_unverified", "declared_listener_absent") for v in value["findings"]))
        self.assertIn(18555, {v["port"] for v in value["unexpected_exposure"]})
        self.assertNotIn(8554, {v["port"] for v in value["unexpected_exposure"]})
        evidence = self.closed_evidence()
        # Wait for nginx's old generation to relinquish the closed listening sockets.
        deadline = time.monotonic() + 5
        while any(s.socket.port == 8554 for s in listeners.observe_sockets(self.host)) and time.monotonic() < deadline:
            time.sleep(0.05)
        closed = observe(evidence)
        missing = [v for v in closed["findings"] if v["code"] == "declared_listener_absent"]
        self.assertEqual({v["instance_id"] for v in missing}, {self.instance_id})
        self.assertEqual(closed["admission"]["recorded_stage"], "ingress_withdrawn")
        self.assertFalse(closed["admission"]["current_proof"])
        self.assertIn({"code": "application_admission_unverified"}, closed["findings"])
        self.host.owned_write(PREVIEW / "report.json", json.dumps(closed, sort_keys=True) + "\n")

    def test_application_closure_proven_by_lane_a(self):
        import network_seam_fixture as seam_fixture
        with seam_fixture.owners() as (admission, _, seam):
            # Only registry setup is a fixture boundary. Every process, cgroup,
            # firewall and nginx observation below runs against the container.
            class FixtureHost(Host):
                def read_registry(self):
                    return admission.read_owned(self, PREVIEW / "registry.json", lambda value: value)
            host = FixtureHost()
            entry, old, candidate, transition, _ = seam_fixture.build(host, instance_id=self.instance_id,
                ports=(self.old.endpoints[0].port, self.candidate.endpoints[0].port))
            host.owned_write(PREVIEW / "registry.json", json.dumps({"instances": {self.instance_id: entry}}), mode=0o600)
            edge.prepare_boot(host, self.instance_id)  # As bootstrap does.
            self.http_site.unlink()
            self.http_site = Path("/etc/nginx/sites-available/foundry-" + entry["name"] + ".conf")
            self.assertFalse(self.http_site.exists())
            host.owned_write(self.http_site, listeners._feature_projection(entry, old.topology, old.profile, old.resolution.endpoints)["http"])
            enabled = Path("/etc/nginx/sites-enabled") / self.http_site.name
            self.assertFalse(enabled.exists())
            enabled.symlink_to(self.http_site)
            self.addCleanup(enabled.unlink, missing_ok=True)
            paths = []
            def remove_units():
                for path in paths:
                    host.run(["systemctl", "stop", path.name], timeout=15)
                    path.unlink()
                host.run(["systemctl", "daemon-reload"])
            self.addCleanup(remove_units)
            for role, unit in old.units.items():
                path = Path("/etc/systemd/system") / unit
                self.assertFalse(path.exists())
                endpoint = next(e for e in old.resolution.endpoints if (e.role, e.ordinal) == (role.role, role.ordinal))
                host.owned_write(path, "[Service]\nType=simple\nRestart=no\nKillMode=control-group\n"
                    "Environment=FOUNDRY_DISPOSABLE_HOST=1\n"
                    f"ExecStart=/usr/bin/python3 -I {Path(__file__).resolve()} --echo {endpoint.address} {endpoint.port}\n")
                paths.append(path)
            host.run(["systemctl", "daemon-reload"])
            host.run(["systemctl", "start", *old.units.values()], timeout=20)
            for endpoint in old.resolution.endpoints:
                deadline = time.monotonic() + 5
                while True:
                    try:
                        with socket.create_connection((endpoint.address, endpoint.port), timeout=1) as connection:
                            connection.settimeout(1)
                            connection.sendall(b"systemd-echo")
                            self.assertEqual(connection.recv(256), b"systemd-echo")
                        break
                    except OSError:
                        if time.monotonic() >= deadline:
                            raise
                        time.sleep(0.05)
            with self.assertRaises(c.DeployError) as alive:
                seam.close(host, entry, transition, candidate.resolution, candidate.units)
            self.assertEqual(alive.exception.code, "network_backend_alive")
            host.run(["systemctl", "stop", *old.units.values()], timeout=20)
            evidence = seam.close(host, entry, transition, candidate.resolution, candidate.units)
            self.assertEqual(evidence.stage, c.ClosureStage.APPLICATION_CLOSED)
            self.assertEqual(set(evidence.units), set(transition.affected_units))
            self.assertTrue(set(candidate.resolution.endpoints) <= set(evidence.endpoints))
            self.assertIsNotNone(evidence.backend_exit_sha256)
            self.assertIsNotNone(evidence.old_reference_isolation_sha256)
            workers = edge._worker_identities(host)
            repeated = seam.close(host, entry, transition, candidate.resolution, candidate.units)
            # No reload, so no new worker; one of the first withdrawal may still leave.
            self.assertLessEqual(set(edge._worker_identities(host)), set(workers))
            for field in ("stage", "units", "endpoints", "ingress_sha256", "backend_exit_sha256", "old_reference_isolation_sha256"):
                self.assertEqual(getattr(evidence, field), getattr(repeated, field))
            self.reachable(False)
            host.owned_write(PREVIEW / "adapter-closure.json", json.dumps(c.record_document(evidence), sort_keys=True) + "\n")


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "--echo":
        import signal
        c.require(os.environ.get("FOUNDRY_DISPOSABLE_HOST") == "1" and os.geteuid() == 0
                  and Path("/.dockerenv").exists(), "acceptance_forbidden", "Echo units require a disposable container.")
        backend = EchoBackend(c.AllocatedEndpoint("fixture", "echo", sys.argv[2], int(sys.argv[3]), 1), None)
        def stop_echo(signum, frame):
            raise SystemExit(0)
        signal.signal(signal.SIGTERM, stop_echo)
        try:
            while True:
                signal.pause()
        finally:
            backend.close()
    else:
        unittest.main()
