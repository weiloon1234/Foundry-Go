"""Network unit regressions; all host commands are fake and all files task-owned."""
from dataclasses import replace
import errno
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
import socket
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
import certificates
import contracts as c
import edge
import feature_network
import firewall
import listeners
import host as host_module
import report
import topology as t
from host import Host, Paths
from test_contracts import fixture
from test_host_capabilities import BOOT, CURRENT, DIGEST, INSTANCE, OLD, OPERATION, OTHER, declaration, profile, resolution


def network_topology(mode="edge"):
    value = declaration()
    value["roles"][1]["listeners"]["ingress"]["tls"] = mode
    return t.parse_topology(value)


def network_profile():
    value = profile()
    value["instance_id"] = INSTANCE
    value["listeners"]["relay.ingress"]["source_cidrs"].append("2001:db8:1::/64")
    value["listeners"]["relay.ingress"]["dns"]["public_addresses"].append("2001:db8::10")
    return t.parse_profile(value, t.parse_topology(declaration()))


def runtime(identity=CURRENT, port=18000):
    value = resolution()
    value["id"] = identity
    value["roles"] = ["http", "relay", "worker"]
    value["environments"] = [{"role": role, "path": f"runtime/{identity}/{role}/app.env", "sha256": OTHER}
                             for role in value["roles"]]
    value["endpoints"] = [{"role": "http", "listener": "http", "address": "127.0.0.1", "port": port},
                          {"role": "relay", "listener": "ingress", "address": "127.0.0.1", "port": port + 1}]
    return c.RuntimeResolution.parse(value)


from network_firewall_fixture import ROOT as UFW_FIXTURES, rule_file as standard_rules, live_rules as standard_live


def rule_file(stem, chain=None, family=4):
    return standard_rules(stem, INSTANCE if chain else None, family)


def live_rules(open_rules=(), family=4):
    return standard_live(INSTANCE, family, open_rules)


class SocketTests(unittest.TestCase):
    def test_dns_lookup_failure_is_explicit_and_nonfatal(self):
        binding = network_profile().listeners[0][1]
        for error in (socket.gaierror(-2, 'not found'), OSError('resolver failed')):
            with self.subTest(error=type(error).__name__), patch.object(host_module, 'resolve_addresses', side_effect=error):
                result = listeners.external_dns(binding, listeners.observe_dns(binding))
            self.assertEqual(result['state'], 'unresolved')
            self.assertIsNone(result['addresses_match'])
            self.assertEqual(len(result['instructions']), 2)

    def test_dns_timeout_is_unavailable_and_retains_required_records(self):
        binding = network_profile().listeners[0][1]
        with patch.object(host_module, 'resolve_addresses', side_effect=subprocess.TimeoutExpired('resolver', 2)) as resolve:
            observation = listeners.observe_dns(binding)
        resolve.assert_called_once_with(binding.hostname, 2)
        result = listeners.external_dns(binding, observation)
        self.assertEqual(result['state'], 'unavailable')
        self.assertIsNone(result['addresses_match'])
        self.assertIsNone(result['addresses'])
        self.assertEqual([i['address'] for i in result['instructions']], list(binding.public_addresses))

    def test_dns_resolved_addresses_are_observation_not_exposure_permission(self):
        binding = network_profile().listeners[0][1]
        with patch.object(host_module, 'resolve_addresses', return_value=[*binding.public_addresses, binding.public_addresses[0]]):
            result = listeners.external_dns(binding, listeners.observe_dns(binding))
        self.assertEqual(result['state'], 'resolved')
        self.assertTrue(result['addresses_match'])
        self.assertEqual(set(result['addresses']), set(binding.public_addresses))
        self.assertEqual(result['cutover'], 'pending_external_dns')
        self.assertIsNone(result['provider_dns_only'])

    def test_report_shows_unresolved_dns_and_required_records(self):
        with patch.object(host_module, 'resolve_addresses', side_effect=socket.gaierror(-2, 'missing')), \
                patch.object(listeners, 'observe_sockets', return_value=()), \
                patch.object(listeners, 'process_members', return_value=frozenset()), patch.object(firewall, 'observe'):
            result = report.declared_network(Mock(), network_profile(), topology=network_topology())
        self.assertEqual(result['dns'][0]['state'], 'unresolved')
        self.assertEqual([i['type'] for i in result['dns'][0]['instructions']], ['A', 'AAAA'])
        self.assertIn({'code': 'external_dns_observation_unresolved', 'hostname': result['dns'][0]['hostname']}, result['findings'])

    def test_protocol_family_address_and_wildcards_are_not_port_only(self):
        tcp = listeners.SocketIdentity("tcp", 4, "203.0.113.10", 9443)
        self.assertFalse(listeners.conflicts(tcp, replace(tcp, transport="udp")))
        self.assertFalse(listeners.conflicts(tcp, replace(tcp, address="203.0.113.11")))
        self.assertTrue(listeners.conflicts(tcp, listeners.SocketIdentity("tcp", 6, "::", 9443)))
        self.assertTrue(listeners.conflicts(tcp, replace(tcp, address="0.0.0.0")))

    def test_reservation_prevents_a_b_a_reuse_and_live_socket_collision(self):
        a = runtime(OLD)
        reserved = listeners.private_claims(INSTANCE, a, network_topology())
        observed = (listeners.ObservedSocket(listeners.SocketIdentity("tcp", 4, "0.0.0.0", 18002), (23,)),)
        allocated = listeners.allocate_private(INSTANCE, ((c.UnitIdentity(INSTANCE, "http", 1), "http"), (c.UnitIdentity(INSTANCE, "relay", 1), "ingress")), reserved, observed,
                                                first=18000, last=18005)
        self.assertEqual([e.port for e in allocated], [18003, 18004])
        with self.assertRaises(c.DeployError):
            listeners.require_available(reserved, reserved, ())

    def test_actual_udp_and_tcp_owners_are_checked(self):
        claim = listeners.public_claims(network_profile())[0]
        line = 'LISTEN 0 511 203.0.113.10:9443 0.0.0.0:* users:(("nginx",pid=9,fd=6))\n'
        observed = listeners.parse_sockets(line, "tcp", 4)
        self.assertEqual(listeners.ownership_findings((claim,), observed, {"nginx": {9}}, edge_verified=True), [])
        self.assertEqual(listeners.ownership_findings((claim,), observed, {"nginx": {8}}, edge_verified=True)[0]["code"],
                         "listener_owner_unverified")
        udp = listeners.ObservedSocket(replace(claim.socket, transport="udp"), (9,))
        self.assertIn("unexpected_public_listener", [v["code"] for v in listeners.ownership_findings((claim,), (udp,), {})])

    def test_external_dns_is_instructions_and_observation_not_provider_proof(self):
        binding = network_profile().listeners[0][1]
        observation = c.DNSObservation(binding.hostname, binding.public_addresses, c.now(), "recursive")
        result = listeners.external_dns(binding, observation)
        self.assertTrue(result["addresses_match"])
        self.assertFalse(result["provider_write"])
        self.assertIsNone(result["provider_dns_only"])
        self.assertEqual(result["cutover"], "pending_external_dns")
        self.assertEqual([v["type"] for v in result["instructions"]], ["A", "AAAA"])

    def test_ingress_does_not_authorize_start_until_exit_and_isolation(self):
        old, candidate = runtime(OLD), runtime(CURRENT, 19000)
        claims = listeners.public_claims(network_profile())
        fw = firewall.FirewallObservation(INSTANCE, BOOT, True, DIGEST, (9443,), tuple(c.socket for c in claims))
        ng = edge.EdgeObservation(INSTANCE, BOOT, ("http", "relay"), True, OTHER, ((19, 7),))
        units = tuple(c.UnitIdentity(INSTANCE, role, 1) for role in ("http", "relay"))
        evidence = listeners.ingress_evidence(OPERATION, BOOT, old, candidate, units, DIGEST, fw, ng, claims=claims)
        self.assertIs(evidence.stage, c.ClosureStage.INGRESS_WITHDRAWN)
        self.assertIsNone(evidence.backend_exit_sha256)
        with self.assertRaises(c.DeployError):
            listeners.complete_closure(evidence, candidate, backend_exit_sha256=None,
                                       reserved=candidate.endpoints, old_references=old.endpoints)
        with self.assertRaises(c.DeployError):
            listeners.complete_closure(evidence, candidate, backend_exit_sha256=DIGEST,
                                       reserved=candidate.endpoints, old_references=candidate.endpoints)
        closed = listeners.complete_closure(evidence, candidate, backend_exit_sha256=DIGEST,
                                           reserved=candidate.endpoints, old_references=old.endpoints)
        self.assertIs(closed.stage, c.ClosureStage.APPLICATION_CLOSED)
        self.assertEqual(c.ClosureEvidence.parse(c.record_document(closed)), closed)
        # An operation that starts nothing is never refused. Its evidence leaves the reachable address out.
        stopped = listeners.complete_closure(evidence, candidate, backend_exit_sha256=DIGEST, reserved=candidate.endpoints,
                                             old_references=(*old.endpoints, candidate.endpoints[0]), starts=False)
        self.assertEqual(set(closed.endpoints) - set(stopped.endpoints), {candidate.endpoints[0]})
        self.assertIs(stopped.stage, c.ClosureStage.APPLICATION_CLOSED)
        with self.assertRaises(c.DeployError):
            listeners.complete_closure(evidence, candidate, backend_exit_sha256=None, reserved=candidate.endpoints,
                                       old_references=(), starts=False)
        with self.assertRaises(c.DeployError):
            listeners.ingress_evidence(OPERATION, BOOT, old, candidate, units, DIGEST, replace(fw, sockets=()), ng, claims=claims)


class NetworkHostTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = Host(Paths(Path(temporary.name)))
        self.profile = network_profile()
        self.claims = listeners.public_claims(self.profile)
        self.calls = []
        self.live = {4: live_rules(), 6: live_rules(family=6)}
        self.host.run = self.command
        self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), BOOT)
        self.host.owned_write(self.host.paths.p("/etc/default/ufw"), 'IPV6=yes\nDEFAULT_INPUT_POLICY="DROP"\nDEFAULT_FORWARD_POLICY="DROP"\nDEFAULT_OUTPUT_POLICY="ACCEPT"\nMANAGE_BUILTINS=no\n')
        self.host.owned_write(self.host.paths.p("/etc/ufw/ufw.conf"), "ENABLED=yes\n")
        for suffix in ("", "6"):
            for stem in ("before", "user", "after"):
                self.host.owned_write(self.host.paths.p(f"/etc/ufw/{stem}{suffix}.rules"), rule_file(stem, True, 6 if suffix else 4))

        for name in ("ufw-init", "ufw-init-functions"):
            self.host.owned_write(self.host.paths.p("/usr/lib/ufw/" + name), (UFW_FIXTURES / name).read_text())

    def command(self, args, **kwargs):
        self.calls.append((args, kwargs))
        if args == ["ufw", "status"]:
            output = "Status: active\n"
        elif args[-1] == "--version":
            output = "iptables v1.8.10 (legacy)\n"
        elif args[0] in ("iptables-save", "ip6tables-save"):
            output = self.live[6 if args[0].startswith("ip6") else 4]
        elif args[0] == "nft":
            output = '{"nftables": []}'
        elif args[:4] == ["ip", "-j", "address", "show"]:
            output = json.dumps([{"addr_info": [{"local": a} for a in self.profile.listeners[0][1].public_addresses]}])
        elif args[0] == "ip":
            output = "[]"
        elif args[0].endswith("-restore"):
            body = kwargs["input"]
            rules = [tuple(line.split()[2:]) for line in body.splitlines() if line.startswith("-A ")]
            self.live[6 if args[0].startswith("ip6") else 4] = live_rules(rules, 6 if args[0].startswith("ip6") else 4)
            output = ""
        else:
            raise AssertionError(args)
        return subprocess.CompletedProcess(args, 0, output, "")

    def test_full_observation_and_runtime_exposure_never_write_persistent_allows(self):
        before = firewall.observe(self.host, INSTANCE, self.claims)
        snapshot = {p: self.host.paths.p(p).read_bytes() for p in firewall.FILES}
        opened = firewall.open_runtime(self.host, INSTANCE, self.claims, self.profile.listeners,
                                       closed_sha256=before.sha256, authorize=lambda: True)
        self.assertFalse(opened.closed)
        self.assertEqual(snapshot, {p: self.host.paths.p(p).read_bytes() for p in firewall.FILES})
        self.assertFalse(any(args[:2] == ["ufw", "allow"] for args, _ in self.calls))
        closed = firewall.withdraw(self.host, INSTANCE, self.claims)
        self.assertTrue(closed.closed)
        self.assertEqual(before.sha256, closed.sha256)

    def test_foreign_allow_routed_allow_ipv6_allow_and_default_allow_refuse(self):
        original = self.live.copy()
        variants = ((4, "-A INPUT -j ACCEPT\n"), (4, "-A FORWARD -i eth1 -j ACCEPT\n"),
                    (6, "-A INPUT -p tcp -m multiport --dports 9000:9999 -j ACCEPT\n"))
        for family, rule in variants:
            with self.subTest(family=family, rule=rule):
                self.live = original.copy()
                self.live[family] = self.live[family].replace("COMMIT", rule + "COMMIT")
                with self.assertRaises(c.DeployError):
                    firewall.observe(self.host, INSTANCE, self.claims)
        self.live = original.copy()
        self.live[4] = self.live[4].replace(":INPUT DROP", ":INPUT ACCEPT")
        with self.assertRaises(c.DeployError):
            firewall.observe(self.host, INSTANCE, self.claims)
        self.assertFalse(any(args[0].endswith("-restore") for args, _ in self.calls))

    def test_persistent_foreign_allow_and_missing_ipv6_fail_before_open(self):
        path = self.host.paths.p("/etc/ufw/user6.rules")
        path.write_text(path.read_text().replace("COMMIT", "-A ufw6-user-input -j ACCEPT\nCOMMIT"))
        with self.assertRaises(c.DeployError):
            firewall.observe(self.host, INSTANCE, self.claims)
        path.unlink()
        with self.assertRaises(c.DeployError):
            firewall.observe(self.host, INSTANCE, self.claims)

    def test_failed_second_family_open_closes_first_and_never_returns_success(self):
        before = firewall.observe(self.host, INSTANCE, self.claims)
        normal = self.command
        failed = False
        def fail_once(args, **kwargs):
            nonlocal failed
            if args[0] == "ip6tables-restore" and not failed:
                failed = True
                raise c.DeployError("injected", "second family failed")
            return normal(args, **kwargs)
        self.host.run = fail_once
        with self.assertRaises(c.DeployError):
            firewall.open_runtime(self.host, INSTANCE, self.claims, self.profile.listeners,
                                  closed_sha256=before.sha256, authorize=lambda: True)
        self.assertTrue(firewall.observe(self.host, INSTANCE, self.claims).closed)

    def test_persistent_projection_preserves_foreign_bytes_and_is_idempotent(self):
        self.assertNotEqual(firewall.chain_name(INSTANCE), firewall.chain_name(OLD))
        old = rule_file("before")
        changed = firewall.persistent_projection(old, INSTANCE)
        self.assertEqual(changed, firewall.persistent_projection(changed, INSTANCE))
        added = [line for line in changed.splitlines(True) if line not in old.splitlines(True)]
        reconstructed = changed
        for line in added:
            reconstructed = reconstructed.replace(line, "", 1)
        self.assertEqual(reconstructed, old)
        self.assertNotIn("ACCEPT", "".join(added))

    def test_scoped_withdrawal_preserves_unaffected_instance_rules(self):
        retained = tuple(replace(claim, role="retained", socket=replace(claim.socket, port=9444)) for claim in self.claims)
        binding = replace(self.profile.listeners[0][1], ports=(9444,))
        bindings = (*self.profile.listeners, ("retained.ingress", binding))
        for family in (4, 6):
            _, rules = firewall.exposure_rules(INSTANCE, (*self.claims, *retained), bindings, family)
            self.live[family] = live_rules(rules, family)
        closed = firewall.withdraw(self.host, INSTANCE, self.claims, retained_claims=retained, bindings=bindings)
        self.assertTrue(closed.closed)
        for family in (4, 6):
            self.assertIn("--dport 9444", self.live[family])
            self.assertNotIn("--dport 9443", self.live[family])

    def test_failed_top_level_stream_integration_restores_existing_layout(self):
        import hashlib
        main = "include /etc/nginx/modules-enabled/*.conf;\nhttp {}\n"
        self.host.owned_write(self.host.paths.p("/etc/nginx/nginx.conf"), main)
        with patch.object(self.host, "run", side_effect=c.DeployError("nginx_invalid", "injected")):
            with self.assertRaises(c.DeployError):
                edge.install_stream_include(self.host, reviewed_nginx_sha256=hashlib.sha256(main.encode()).hexdigest())
        self.assertFalse(self.host.paths.p(edge.STREAM_INCLUDE).exists())
        self.assertEqual(self.host.paths.p("/etc/nginx/nginx.conf").read_text(), main)

    def test_registry_boot_preserves_initialized_routes_and_initializes_only_empty_feature_neighbors(self):
        virgin, legacy = OLD, CURRENT
        entries = {identifier: {"profile": {"instance_id": identifier}, "topology": {"schema": schema}}
                   for identifier, schema in ((INSTANCE, 2), (virgin, 2), (legacy, 1))}
        directory = edge._runtime(self.host, INSTANCE)
        resolution = runtime()
        edge.retain_references(self.host, INSTANCE, resolution)
        projection = edge.stream_projection(network_profile(), resolution, "web.example.org", topology=network_topology())
        for name, content in {**projection, "http-open.conf": edge.HTTP_GATE}.items():
            (directory / name).write_text(content)
        refs = edge._reference_path(self.host, INSTANCE)
        before = {path: path.read_bytes() for path in (*directory.iterdir(), refs)}
        with patch.object(self.host, "read_registry", return_value={"instances": entries}):
            for _ in range(2):
                feature_network.prepare_boot(self.host)
                self.assertEqual(before, {path: path.read_bytes() for path in (*directory.iterdir(), refs)})
                self.assertEqual([], list((directory.parent / virgin).iterdir()))
                self.assertEqual((), edge.retained_references(self.host, virgin))
                self.assertFalse((directory.parent / legacy).exists())
                self.assertFalse(edge._reference_path(self.host, legacy).exists())

    def test_same_boot_never_inspects_routes_even_during_scoped_withdrawal(self):
        directory = edge._runtime(self.host, INSTANCE)
        edge.retain_references(self.host, INSTANCE, runtime())
        refs = edge._reference_path(self.host, INSTANCE)
        removed = directory / "stream-relay.ingress.conf"
        removed.write_text("being withdrawn")
        files = {directory / "http-open.conf": edge.HTTP_GATE.encode(),
                 directory / "stream-bad.conf": b"invalid nginx input",
                 directory / ".http-open.conf.interrupted": b"writer residue", refs: refs.read_bytes()}
        for path, data in files.items():
            path.write_bytes(data)
        read = edge.read_json
        def withdraw(path):
            value = read(path)
            self.assertEqual(path, refs)
            removed.unlink()
            return value
        with patch.object(edge, "read_json", side_effect=withdraw), patch.object(
                Path, "glob", side_effect=AssertionError("listed routes")), patch.object(
                Path, "iterdir", side_effect=AssertionError("listed routes")), patch.object(self.host, "owned_write") as write:
            edge.prepare_boot(self.host, INSTANCE)
            write.assert_not_called()
        self.assertFalse(removed.exists())
        self.assertEqual(files, {p: p.read_bytes() for p in files})

    def test_other_boot_uses_base_cleanup_and_errors(self):
        directory = edge._runtime(self.host, INSTANCE)
        ref = edge._reference_path(self.host, INSTANCE)
        prior = json.dumps({"boot_id": OLD, "endpoints": []})
        for label, record, name, error in (
                ("virgin", None, None, None), ("missing record", None, "http-open.conf", None),
                ("empty previous boot", prior, None, None), ("previous stream", prior, "stream-relay.conf", None),
                ("foreign conf", prior, "unknown.conf", None), ("hidden conf", prior, ".old.conf", None),
                ("obsolete payload", json.dumps({"boot_id": OLD, "endpoints": [{}]}), "http-open.conf", None),
                ("invalid JSON", "{", "http-open.conf", "invalid_json"),
                ("missing boot id", "{}", "http-open.conf", "KeyError"),
                ("invalid boot id", '{"boot_id":"bad"}', "http-open.conf", "invalid_contract"),
                ("unsafe route", prior, "stream-symlink.conf", "unsafe_path"),
                ("unsafe route and invalid JSON", "{", "stream-symlink.conf", "unsafe_path")):
            with self.subTest(state=label):
                ref.unlink(missing_ok=True)
                if record is not None:
                    self.host.owned_write(ref, record)
                gate = directory / name if name else None
                residue = directory / ".http-open.conf.partial"
                residue.write_bytes(b"inert")
                if error == "unsafe_path":
                    gate.symlink_to(residue)
                elif gate:
                    gate.write_text("fixture")
                if error:
                    with self.assertRaises((c.DeployError, KeyError)) as caught:
                        edge.prepare_boot(self.host, INSTANCE)
                    self.assertEqual(getattr(caught.exception, "code", "KeyError"), error)
                    self.assertTrue(gate.exists())
                    self.assertEqual(ref.read_text(), record)
                    gate.unlink()
                else:
                    edge.prepare_boot(self.host, INSTANCE)
                    self.assertEqual(c.read_json(ref), {"boot_id": BOOT, "endpoints": []})
                    self.assertEqual(list(directory.glob("*.conf")), [])
                self.assertEqual(residue.read_bytes(), b"inert")

    def test_first_reference_read_error_preserves_serving_gate(self):
        gate = edge._runtime(self.host, INSTANCE) / "http-open.conf"
        gate.write_text(edge.HTTP_GATE)
        edge.retain_references(self.host, INSTANCE, runtime())
        reference = edge._reference_path(self.host, INSTANCE)
        before = reference.read_bytes()
        error = OSError(errno.EIO, "injected reference read failure")
        with patch.object(edge, "read_json", side_effect=[error, c.read_json(reference)]) as read:
            with self.assertRaises(OSError) as caught:
                edge.prepare_boot(self.host, INSTANCE)
        self.assertIs(caught.exception, error)
        read.assert_called_once_with(reference)
        self.assertEqual(reference.read_bytes(), before)
        self.assertEqual(gate.read_text(), edge.HTTP_GATE)

    def test_a_capture_adds_what_nginx_serves_and_never_reloads_or_waits_for_a_worker(self):
        served = []
        def nginx(args, **kwargs):
            self.assertEqual(args, ["nginx", "-T"], "a capture only reads")
            body = "".join(f"server {{ location / {{ proxy_pass http://127.0.0.1:{port}; }} }}" for port in served)
            return subprocess.CompletedProcess(args, 0, "# configuration file /etc/nginx/nginx.conf:\nhttp { " + body + " }\n", "")
        ports = lambda references: [reference.port for reference in references]
        with patch.object(self.host, "run", side_effect=nginx), \
                patch.object(edge, "_worker_identities", side_effect=AssertionError("waited for another site")):
            self.assertEqual(edge.captured_references(self.host), ())
            for now, captured in (([19001], [19001]), ([19002], [19001, 19002]), ([], [19001, 19002])):
                served[:] = now
                self.assertEqual(ports(edge.retain_global_references(self.host)), captured)
                self.assertEqual(ports(edge.captured_references(self.host)), captured)
            # No worker survives a restart of the server, so its capture starts again.
            self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), OLD)
            self.assertEqual(edge.captured_references(self.host), ())
            served[:] = [19003]
            self.assertEqual(ports(edge.retain_global_references(self.host)), [19003])
            intact = json.loads(edge._captured_path(self.host).read_text())
            known, = intact["sockets"]
            for damaged in ("", "{", *map(json.dumps, ({}, [], None, *({**intact, "sockets": sockets} for sockets in (
                    None, [None], [{"port": 19003}], [{**known, "address": "x"}]))))):  # Never read as a server without routes.
                self.host.owned_write(edge._captured_path(self.host), damaged, mode=0o600)
                with self.subTest(damaged), self.assertRaisesRegex(c.DeployError, "nginx-references.json, is damaged"):
                    edge.captured_references(self.host)

    def test_rejected_tls_open_removes_new_gate_and_stream_before_another_nginx_check(self):
        directory = edge._runtime(self.host, INSTANCE)
        stream = directory / "stream-relay.ingress.conf"
        gate = directory / "http-open.conf"
        resolution = runtime()
        self.host.owned_write(self.host.paths.state / "network/nginx-references.json",
                              json.dumps({"boot_id": BOOT, "sockets": []}))
        def nginx(args, **kwargs):
            self.assertIn(args, (["nginx", "-T"], ["nginx", "-t", "-q"]))
            if stream.exists():
                self.assertIn("ssl_certificate ", stream.read_text())
                self.assertEqual(gate.read_text(), edge.HTTP_GATE)
                raise c.DeployError("command_failed", "nginx rejects the TLS stream")
            return subprocess.CompletedProcess(args, 0, "# configuration file /etc/nginx/nginx.conf:\n", "")
        with patch.object(self.host, "run", side_effect=nginx), patch.object(edge, "_worker_identities", return_value=()):
            with self.assertRaises(c.DeployError) as caught:
                edge.open_runtime(self.host, self.profile, resolution, "web.example.org", ("http", "relay"),
                                  topology=network_topology(), authorize=lambda: True)
            self.assertEqual(caught.exception.detail, "nginx rejects the TLS stream")
            self.assertEqual(list(directory.iterdir()), [])
            self.assertEqual(edge.retained_references(self.host, INSTANCE), resolution.endpoints)
            self.host.run(["nginx", "-t", "-q"])

    def test_concurrent_reference_publication_survives_cold_init(self):
        directory = edge._runtime(self.host, INSTANCE)
        glob = Path.glob
        def publish(path, pattern):
            yield from glob(path, pattern)
            if not edge._reference_path(self.host, INSTANCE).exists():
                edge.retain_references(self.host, INSTANCE, runtime())
                (directory / "http-open.conf").write_text(edge.HTTP_GATE)
        # Publish after the cleanup listing. Main re-reads the record before writing.
        with patch.object(Path, "glob", autospec=True, side_effect=[iter(()), publish(directory, "*.conf")]):
            edge.prepare_boot(self.host, INSTANCE)
        self.assertEqual(edge.retained_references(self.host, INSTANCE), runtime().endpoints)
        self.assertEqual((directory / "http-open.conf").read_text(), edge.HTTP_GATE)

    def test_cold_init_checks_boot_id_of_replaced_reference(self):
        directory = edge._runtime(self.host, INSTANCE)
        gate = directory / "http-open.conf"
        gate.write_text(edge.HTTP_GATE)
        reference = edge._reference_path(self.host, INSTANCE)
        self.host.owned_write(reference, json.dumps({"boot_id": OLD, "endpoints": []}))
        def replace_during_cleanup():
            yield gate
            self.host.owned_write(reference, json.dumps({"boot_id": OPERATION, "endpoints": []}))
        with patch.object(Path, "glob", side_effect=[iter([gate]), replace_during_cleanup()]):
            edge.prepare_boot(self.host, INSTANCE)
        self.assertFalse(gate.exists())
        self.assertEqual(c.read_json(reference), {"boot_id": BOOT, "endpoints": []})

    def test_boot_and_reload_keep_reference_quarantine_until_new_boot(self):
        edge.prepare_boot(self.host, INSTANCE)
        first = runtime(OLD)
        edge.retain_references(self.host, INSTANCE, first)
        directory = edge._runtime(self.host, INSTANCE)
        (directory / "http-open.conf").write_text('"" 1;\n')
        for name, text in edge.stream_projection(network_profile(), first, "web.example.org", topology=network_topology()).items():
            (directory / name).write_text(text)
        routes = {path: path.read_bytes() for path in directory.iterdir()}
        edge.prepare_boot(self.host, INSTANCE)
        self.assertEqual(edge.retained_references(self.host, INSTANCE), first.endpoints)
        self.assertEqual({path: path.read_bytes() for path in directory.iterdir()}, routes)
        self.host.paths.p("/proc/sys/kernel/random/boot_id").write_text(OPERATION)
        edge.prepare_boot(self.host, INSTANCE)
        self.assertEqual([], list(directory.iterdir()))
        self.assertEqual(edge.retained_references(self.host, INSTANCE), ())


class ProjectionTests(unittest.TestCase):
    def test_stream_is_top_level_tls_only_dual_family_and_uses_resolved_backends(self):
        text = edge.stream_projection(network_profile(), runtime(), "web.example.org", topology=network_topology())["stream-relay.ingress.conf"]
        self.assertIn("listen [2001:db8::10]:9443 ssl ipv6only=on;", text)
        self.assertIn("proxy_pass 127.0.0.1:18001;", text)
        self.assertIn("ssl_protocols TLSv1.2 TLSv1.3;", text)
        self.assertIn("deny all;", text)
        self.assertNotIn("proxy_protocol", text)
        self.assertTrue(edge._top_level_include("include /etc/nginx/modules-enabled/*.conf;\nhttp {}", "/etc/nginx/modules-enabled/*.conf"))
        self.assertFalse(edge._top_level_include("http { include /etc/nginx/modules-enabled/*.conf; }", "/etc/nginx/modules-enabled/*.conf"))

    def test_http_gate_preserves_upload_configuration_and_is_instance_local(self):
        from provision import _template
        tools = Path(__file__).resolve().parents[1]
        _, _, entry = fixture()
        original = _template(tools, "nginx-https.conf", entry)
        gated = edge.gate_http(INSTANCE, original)
        self.assertEqual(gated.count("return 503;"), 2)
        self.assertIn("include /run/foundry/edge/" + INSTANCE, gated)
        self.assertIn("default 0;", gated)
        restored = gated.split("}\n", 1)[1].replace("    if ($fdy_" + INSTANCE.replace("-", "") + "_open = 0) { return 503; }\n", "")
        self.assertEqual(restored, original)
        self.assertNotEqual(gated, edge.gate_http(OLD, original))

    def test_report_distinguishes_recorded_ingress_from_complete_closure(self):
        from test_host_capabilities import closure
        document = closure()
        document.update(stage="ingress_withdrawn", backend_exit_sha256=None, old_reference_isolation_sha256=None)
        evidence = c.ClosureEvidence.parse(document)
        with patch.object(listeners, "observe_sockets", return_value=()), \
                patch.object(listeners, "process_members", return_value=frozenset()), \
                patch.object(listeners, "observe_dns", side_effect=OSError), \
                patch.object(firewall, "observe"):
            result = report.declared_network(Mock(), network_profile(), topology=network_topology(), closure=evidence)
        self.assertEqual(result["admission"]["recorded_stage"], "ingress_withdrawn")
        self.assertFalse(result["admission"]["current_proof"])
        self.assertIn({"code": "application_admission_unverified"}, result["findings"])
        self.assertNotIn(DIGEST, json.dumps(result))
        self.assertNotIn(OTHER, json.dumps(result))


class NetworkCertificateTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = Host(Paths(Path(temporary.name)))
        _, _, self.entry = fixture()
        self.entry["profile"]["instance_id"] = INSTANCE
        self.entry["certificate"]["zone_ref"] = "example.org"
        self.host.journal = Mock()
        for name, content in certificates._units(self.entry).items():
            self.host.owned_write(self.host.paths.p("/etc/systemd/system/" + name), content)
        self.calls = []
        def command(args, **kwargs):
            self.calls.append(args)
            output = "DNS:retained.example.org, DNS:" + self.entry["profile"]["domain"] if "-ext" in args else ""
            return subprocess.CompletedProcess(args, 0, output, "")
        self.host.run = command

    def test_san_extension_retains_existing_names_and_changes_only_owned_hook(self):
        credential = self.host.paths.p("/token")
        self.host.owned_write(credential, "dns_cloudflare_api_token = " + "x" * 32 + "\n", mode=0o600)
        original_hook = certificates.RELOAD_HOOK
        with patch.object(certificates, "_identity_ready"), patch.object(certificates, "_renewal_ready"), \
                patch.object(certificates, "_synthetic", return_value=False), \
                patch.object(certificates, "_credentials", return_value=credential), \
                patch.object(certificates, "_resolve_zone", return_value="example.org"), \
                patch.object(certificates, "_renewal_dry_run"), \
                patch.object(certificates, "verify_network_consumers", return_value={"state": "effective", "consumers": 2}):
            certificates.ensure_hostnames(self.host, {}, self.entry, (network_profile(),), topologies=(network_topology(),))
            claim = certificates._network_claim(self.host, self.entry)
            self.assertEqual(set(claim["hostnames"]), {self.entry["profile"]["domain"], "retained.example.org", "relay.example.org"})
            issued = [args for args in self.calls if args[0] == "certbot"]
            self.assertEqual(len(issued), 1)
            self.assertIn(certificates.NETWORK_RELOAD_HOOK, issued[0])
            self.assertEqual(certificates._reload_hook(self.host, self.entry), certificates.NETWORK_RELOAD_HOOK)
            certificates.ensure_hostnames(self.host, {}, self.entry, (network_profile(),), topologies=(network_topology(),))
            self.assertEqual(len([args for args in self.calls if args[0] == "certbot"]), 1)
        self.assertEqual(certificates.RELOAD_HOOK, original_hook)

    def test_retry_of_a_failed_first_issuance_forces_the_network_reload_hook(self):
        credential = self.host.paths.p("/token")
        self.host.owned_write(credential, "dns_cloudflare_api_token = " + "x" * 32 + "\n", mode=0o600)
        renewal = certificates._renewal_path(self.host, self.entry)
        def record(hook):
            self.host.owned_write(renewal, "[renewalparams]\nrenew_hook = " + hook + "\n", mode=0o600)
        record(certificates.RELOAD_HOOK)
        issued, command = [], self.host.run
        def certbot(args, **kwargs):
            if args[0] == "certbot":
                issued.append(args)
                if len(issued) == 1:
                    raise c.DeployError("command_failed", "Issuance failed.")
                # Certbot leaves an identical, not-due lineage and its hook alone unless forced.
                if "--force-renewal" in args:
                    record(certificates.NETWORK_RELOAD_HOOK)
            return command(args, **kwargs)
        def ready(host, entry, *, allow_legacy_hook=False):
            c.require(allow_legacy_hook or certificates.NETWORK_RELOAD_HOOK in renewal.read_text(),
                      "certificate_renewal_invalid", "The lineage lacks the network reload hook.")
        self.host.run = certbot
        with patch.object(certificates, "_identity_ready"), patch.object(certificates, "_renewal_ready", side_effect=ready), \
                patch.object(certificates, "_synthetic", return_value=False), \
                patch.object(certificates, "_credentials", return_value=credential), \
                patch.object(certificates, "_resolve_zone", return_value="example.org"), \
                patch.object(certificates, "_renewal_dry_run"), \
                patch.object(certificates, "verify_network_consumers", return_value={"state": "effective", "consumers": 1}):
            with self.assertRaises(c.DeployError):
                certificates.ensure_hostnames(self.host, {}, self.entry, (network_profile(),), topologies=(network_topology(),))
            certificates.ensure_hostnames(self.host, {}, self.entry, (network_profile(),), topologies=(network_topology(),))
        self.assertEqual(len(issued), 2)
        self.assertIn("--force-renewal", issued[1])

    def test_renewal_check_probes_the_files_of_later_copies(self):
        profile = network_profile()
        binding = profile.listeners[0][1]
        lineage = self.entry["certificate"]["lineage"]
        self.host.owned_write(self.host.paths.p(certificates.CONFIG_DIR + "/live/" + lineage + "/cert.pem"), "fixture")
        claim = {"instance_id": INSTANCE, "hostnames": [binding.hostname],
                 "listeners": {"relay.ingress:" + DIGEST: profile.projection()["listeners"]["relay.ingress"]}}
        self.host.owned_write(certificates._network_claim_path(self.host, self.entry), json.dumps(claim), mode=0o600)
        # Only copy 2 is open: copy 1 has no stream file.
        address, port = binding.public_addresses[0], binding.ports[0]
        self.host.owned_write(self.host.paths.p(edge.RUNTIME + "/" + INSTANCE + "/stream-relay.ingress@2.conf"),
                              f"server {{\n    listen {address}:{port} ssl;\n}}\n")
        with patch.object(certificates, "_identity_ready"), patch.object(certificates, "_renewal_ready"), \
                patch.object(certificates.ssl, "PEM_cert_to_DER_cert", return_value=b"leaf"), \
                patch.object(certificates.ssl, "create_default_context") as context, \
                patch.object(certificates.socket, "create_connection") as connect:
            secured = context.return_value.wrap_socket.return_value.__enter__.return_value
            secured.getpeercert.return_value = b"leaf"
            result = certificates.verify_network_consumers(self.host, self.entry)
        self.assertEqual(result["consumers"], 1)
        self.assertEqual(connect.call_args.args[0], (address, port))

    def test_foreign_zone_refuses_before_claim_or_issuance(self):
        credential = self.host.paths.p("/token")
        self.host.owned_write(credential, "dns_cloudflare_api_token = " + "x" * 32 + "\n", mode=0o600)
        with patch.object(certificates, "_identity_ready"), patch.object(certificates, "_renewal_ready"), \
                patch.object(certificates, "_synthetic", return_value=False), \
                patch.object(certificates, "_credentials", return_value=credential), \
                patch.object(certificates, "_resolve_zone", return_value="other-zone"):
            with self.assertRaises(c.DeployError):
                certificates.ensure_hostnames(self.host, {}, self.entry, (network_profile(),), topologies=(network_topology(),))
        self.assertFalse(certificates._network_claim_path(self.host, self.entry).exists())
        self.assertFalse(any(args[0] == "certbot" for args in self.calls))


if __name__ == "__main__":
    unittest.main()
