"""Declared public listeners of services that Foundry does not manage: declaration, proof, port choice and review."""
import copy
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import uuid

from test_host_capabilities import declaration as topology_declaration, profile as feature_profile
from test_feature_wiring import FeatureWiringFixture
import test_report
from test_report import INSTANCE_ID, SECRET, FixtureHost, instance
import contracts as c
import external_listeners
from host import OperationTimeout
import listeners
import release
import report
import topology as t

ADDRESS, ADDRESS_6, SERVICE = "203.0.113.10", "2001:db8::10", "coturn.service"
TURN = {
    "turn-tls": {"service": SERVICE, "transport": "tcp", "addresses": [ADDRESS], "port": 5349},
    "turn": {"service": SERVICE, "transport": "udp", "addresses": [ADDRESS], "port": 3478},
    "turn-relay": {"service": SERVICE, "transport": "udp", "addresses": [ADDRESS], "port_range": {"first": 49152, "last": 65535}},
}


def turn(name="turn-tls", **changes):
    value = {**copy.deepcopy(TURN[name]), **changes}
    return {name: {key: item for key, item in value.items() if item is not None}}


class DeclarationTests(unittest.TestCase):
    def refuse(self, value, *fragments):
        with self.assertRaises(c.DeployError) as error:
            external_listeners.parse(value)
        self.assertEqual(error.exception.code, "invalid_profile")
        for fragment in fragments:
            self.assertIn(fragment, error.exception.detail)

    def test_both_profile_schemas_accept_the_declaration(self):
        standard = {**instance()["profile"], "external_listeners": TURN}
        self.assertIs(c.validate_profile(standard), standard)
        parsed = t.parse_profile({**feature_profile(), "external_listeners": TURN}, t.parse_topology(topology_declaration()))
        self.assertEqual(parsed.projection()["external_listeners"], TURN)
        self.assertEqual([(v.name, v.first, v.last, v.on_demand) for v in external_listeners.declared(standard)],
                         [("turn", 3478, 3478, False), ("turn-relay", 49152, 65535, True), ("turn-tls", 5349, 5349, False)])
        for empty in ({}, {"external_listeners": {}}):
            self.assertEqual(external_listeners.declared({**instance()["profile"], **empty}), ())

    def test_a_refusal_names_the_listener_and_the_field(self):
        cases = (
            (dict(service=None), "Invalid declaration fields: missing service."), (dict(port=None), "either port or port_range"),
            (dict(port_range={"first": 1, "last": 2}), "either port or port_range"), (dict(proxy="v1"), "Invalid declaration fields: unknown proxy."),
            (dict(addresses=None, adresses=[ADDRESS]), "Invalid declaration fields: missing addresses; unknown adresses."),
            (dict(transport="sctp"), "transport is"), (dict(transport=["tcp"]), "transport is"),
            (dict(port=0), "port is a number"), (dict(port=65536), "port is a number"), (dict(port="5349"), "port is a number"),
            (dict(port=True), "port is a number"),
            (dict(port=None, port_range={"first": 6000, "last": 5000}), "port is a number"),
            (dict(port=None, port_range=[5000, 6000]), "port is a number"),
            (dict(port=None, port_range={"first": 5000}), "port is a number"),
            (dict(addresses=[]), "addresses is a list"), (dict(addresses=ADDRESS), "addresses is a list"),
            (dict(addresses=[ADDRESS] * 17), "addresses is a list"), (dict(addresses=[ADDRESS, ADDRESS]), "one address twice"),
            *((dict(addresses=[value]), "IP addresses on which") for value in
              ("127.0.0.1", "::1", "::ffff:203.0.113.10", "::ffff:cb00:710a", "2001:DB8::10", "2001:db8:0::10", "fe80::1%eth0",
               "turn.example.org", "203.0.113.0/24", "", None, 5)),
            *((dict(service=value), "full name of a systemd service") for value in
              ("coturn", "coturn.socket", ".service", "turn@.service", "a b.service", "../coturn.service", "a\n.service",
               "-H.service", "x" * 250 + ".service", 5)),
            *((dict(service=value), "is managed by Foundry") for value in
              ("nginx.service", "foundry-http@abc-production.service", "foundry-app-abc-relay@1.service",
               "redis-server@foundry.service", "postgresql@18-foundry.service")),
            *((dict(port=value), "never judges") for value in (22, 80, 443)),
            (dict(port=None, port_range={"first": 400, "last": 500}), "never judges"),
        )
        for changes, fragment in cases:
            with self.subTest(**{key: str(value)[:60] for key, value in changes.items()}):
                self.refuse(turn(**changes), "External listener turn-tls: ", fragment)
        for value in ([], "coturn.service", {f"turn-{number}": TURN["turn"] for number in range(33)}):
            self.refuse(value, "at most 32")
        for name in ("Turn", "1turn", "turn.tls", "", "turn tls"):
            self.refuse({name: TURN["turn"]}, "The name of an external listener")
        self.refuse(turn("turn-relay", port_range={"first": 49152, "last": 70000}), "External listener turn-relay: port is")

    def test_accepted_names_and_addresses(self):
        for service in ("openvpn-server@main.service", "mosquitto.service", "game\\x2dserver.service", "postgresql@16-main.service",
                        "redis-server.service", "foundry.service"):
            for address in ("0.0.0.0", "::", ADDRESS_6, "10.0.0.5", "fe80::1"):
                listener, = external_listeners.parse(turn(service=service, addresses=[address]))
                self.assertEqual((listener.service, listener.addresses), (service, (address,)))
        listener, = external_listeners.parse(turn("turn", port=443))
        self.assertEqual((listener.transport, listener.first), ("udp", 443), "A report judges UDP 443")

    def test_one_socket_has_one_declaration(self):
        base = turn("turn-relay")
        for other in (dict(port=50000), dict(port=None, port_range={"first": 65535, "last": 65535}),
                      dict(port=49152, addresses=[ADDRESS_6, ADDRESS])):
            self.refuse({**base, "other": turn("turn", **other)["turn"]}, "turn-relay", "other", "same socket")
        for other in (dict(port=49151), dict(port=50000, addresses=["203.0.113.11"]), dict(port=50000, addresses=["0.0.0.0"]),
                      dict(port=50000, transport="tcp")):
            self.assertEqual(len(external_listeners.parse({**base, "other": turn("turn", **other)["turn"]})), 2)

    def test_a_port_of_an_own_public_listener_cannot_be_external(self):
        topology = t.parse_topology(topology_declaration())
        for changes in (dict(port=9443, addresses=[ADDRESS_6]), dict(port=None, port_range={"first": 9000, "last": 9500})):
            with self.assertRaises(c.DeployError) as error:
                t.parse_profile({**feature_profile(), "external_listeners": turn(**changes)}, topology)
            self.assertEqual(error.exception.code, "invalid_profile")
            self.assertIn("turn-tls declares a port that listeners already binds", error.exception.detail)
        t.parse_profile({**feature_profile(), "external_listeners": turn("turn", port=9443)}, topology)

    def test_releases_may_differ_in_the_declaration(self):
        registered = feature_profile()
        self.assertEqual(release.legacy_profile({**registered, "external_listeners": TURN}), release.legacy_profile(registered))
        self.assertNotEqual(release.legacy_profile({**registered, "domain": "other.example.org"}), release.legacy_profile(registered))


class ExternalReportTests(unittest.TestCase):
    """A standard host, as in the first report of a TURN server beside an application."""
    setUp = test_report.ReportTests.setUp
    COTURN = 700

    def declare(self, value, instance_id=INSTANCE_ID):
        self.host.registry["instances"][instance_id]["profile"]["external_listeners"] = copy.deepcopy(value)

    def members(self, *pids, service=SERVICE):
        group = "/system.slice/" + service
        self.host.outputs[("systemctl", "show", service, "--property=ControlGroup", "--value")] = group + "\n"
        path = self.host.paths.p("/sys/fs/cgroup" + group) / "cgroup.procs"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("".join(f"{pid}\n" for pid in pids))

    def sockets(self, *rows):
        """rows are (transport, address, port, pids); both ss forms of the tools see the same sockets."""
        lines = {}
        for transport, address, port, pids in rows:
            family = 6 if ":" in address else 4
            users = f' users:({",".join(f"(\"program\",pid={pid},fd=3)" for pid in pids)})' if pids else ""
            text = f"[{address}]" if family == 6 else address
            lines.setdefault((transport, family), []).append(f"LISTEN 0 511 {text}:{port} *:*{users} ino:77\n")
        for family in (4, 6):
            for transport, flag in (("tcp", "-t"), ("udp", "-u")):
                output = "".join(lines.get((transport, family), ()))
                self.host.outputs[("ss", "-H", "-l", "-n", "-p", "-e", flag, f"-{family}")] = output
                if transport == "tcp":
                    self.host.outputs[("ss", "-H", "-ltnp", f"-{family}")] = output

    def collect(self):
        with patch("release._process", side_effect=lambda host, pid: {"exe": f"/usr/bin/program-{pid}"}):
            result = report.collect_report(self.host)
        network = result["host"]["network"]
        states = {row["name"]: row["state"] for row in network["external_listeners"] or ()}
        return result, states, [problem["code"] for problem in result["problems"]]

    def test_a_verified_declaration_completes_the_report(self):
        self.members(self.COTURN)
        self.sockets(("tcp", ADDRESS, 5349, [self.COTURN]), ("udp", ADDRESS, 3478, [self.COTURN]),
                     ("udp", ADDRESS, 50000, [self.COTURN]), ("udp", ADDRESS, 50001, [self.COTURN]))
        result, _, codes = self.collect()
        self.assertFalse(result["complete"])
        self.assertEqual(result["problems"], [{"code": "unexpected_public_listener",
            "socket": {"transport": "tcp", "family": 4, "address": ADDRESS, "port": 5349},
            "detail": "tcp [203.0.113.10]:5349; processes: program-700"}])
        self.assertEqual(result["host"]["network"]["external_listeners"], [])
        self.declare(TURN)
        result, states, codes = self.collect()
        self.assertEqual(codes, [])
        self.assertTrue(result["complete"])
        self.assertEqual(result["host"]["network"]["public_listeners"], [5349], "The port stays visible")
        common = {"instance_id": INSTANCE_ID, "service": SERVICE, "family": 4, "address": ADDRESS, "state": "verified"}
        self.assertEqual(result["host"]["network"]["external_listeners"], [
            {**common, "name": "turn", "transport": "udp", "port": 3478},
            {**common, "name": "turn-relay", "transport": "udp", "port_range": {"first": 49152, "last": 65535}, "open_ports": 2},
            {**common, "name": "turn-tls", "transport": "tcp", "port": 5349}])
        self.assertNotIn(SECRET, json.dumps(result))

    def test_another_owner_is_reported_with_its_program(self):
        self.declare(turn())
        self.members(self.COTURN)
        for holders in ([701], [self.COTURN, 701]):
            with self.subTest(holders=holders):
                self.sockets(("tcp", ADDRESS, 5349, holders))
                result, states, codes = self.collect()
                self.assertEqual(states, {"turn-tls": "owner_unverified"})
                self.assertEqual(sorted(codes), ["external_listener_owner_unverified", "unexpected_public_listener"])
                problem = next(p for p in result["problems"] if p["code"] == "external_listener_owner_unverified")
                self.assertEqual(problem["instance_id"], INSTANCE_ID)
                self.assertTrue(problem["detail"].startswith("turn-tls: tcp [203.0.113.10]:5349 is not proven to belong to coturn.service alone"))
                self.assertIn("program-701", problem["detail"])

    def test_an_unknown_holder_or_service_proves_nothing(self):
        self.declare(turn())
        self.sockets(("tcp", ADDRESS, 5349, []))
        self.members(self.COTURN)
        result, states, codes = self.collect()
        self.assertEqual((states, codes), ({"turn-tls": "owner_unverified"},
                                           ["external_listener_owner_unverified", "unexpected_public_listener"]))
        self.assertEqual(result["problems"][0]["detail"], "turn-tls: tcp [203.0.113.10]:5349 is not proven to belong to "
                         "coturn.service alone; processes: not visible to this report.")
        self.sockets(("tcp", ADDRESS, 5349, [self.COTURN]))
        show = ("systemctl", "show", SERVICE, "--property=ControlGroup", "--value")
        for group in ("", "/\n", "/system.slice/absent.service\n", "/system.slice/../coturn.service\n"):
            with self.subTest(group=group):
                self.host.outputs[show] = group
                self.assertEqual(self.collect()[1], {"turn-tls": "owner_unverified"})

    def test_an_address_or_port_that_differs_is_not_the_declared_listener(self):
        self.declare(turn())
        self.members(self.COTURN)
        for transport, address, port in (("tcp", "0.0.0.0", 5349), ("tcp", "::", 5349), ("tcp", ADDRESS_6, 5349), ("tcp", ADDRESS, 5350)):
            with self.subTest(address=address, port=port):
                self.sockets((transport, address, port, [self.COTURN]))
                result, states, codes = self.collect()
                self.assertEqual(states, {"turn-tls": "absent"})
                self.assertEqual(sorted(codes), ["external_listener_absent", "unexpected_public_listener"])
                self.assertIn({"code": "external_listener_absent", "instance_id": INSTANCE_ID, "detail":
                               "turn-tls: coturn.service does not listen on tcp [203.0.113.10]:5349."}, result["problems"])
        self.sockets(("udp", ADDRESS, 5349, [self.COTURN]))
        self.assertEqual(self.collect()[1:], ({"turn-tls": "absent"}, ["external_listener_absent"]))

    def test_every_address_is_proven(self):
        self.declare(turn(addresses=[ADDRESS, ADDRESS_6]))
        self.members(self.COTURN)
        self.sockets(("tcp", ADDRESS, 5349, [self.COTURN]))
        result, _, codes = self.collect()
        self.assertEqual([(row["family"], row["address"], row["state"]) for row in result["host"]["network"]["external_listeners"]],
                         [(4, ADDRESS, "verified"), (6, ADDRESS_6, "absent")])
        self.assertEqual(codes, ["external_listener_absent"])
        self.sockets(("tcp", ADDRESS, 5349, [self.COTURN]), ("tcp", ADDRESS_6, 5349, [self.COTURN]))
        self.assertTrue(self.collect()[0]["complete"])

    def test_an_ipv6_socket_can_hold_the_declared_ipv4_address(self):
        self.declare(turn())
        self.members(self.COTURN)
        self.sockets(("tcp", "::ffff:203.0.113.10", 5349, [self.COTURN]))
        result, states, _ = self.collect()
        self.assertEqual(states, {"turn-tls": "verified"})
        self.assertTrue(result["complete"])

    def test_a_range_needs_no_open_port_and_accepts_only_its_service(self):
        self.declare(turn("turn-relay", transport="tcp"))
        self.members(self.COTURN)
        self.sockets()
        result, states, _ = self.collect()
        self.assertTrue(result["complete"])
        self.assertEqual(result["host"]["network"]["external_listeners"][0]["open_ports"], 0)
        self.sockets(("tcp", ADDRESS, 49152, [self.COTURN]), ("tcp", ADDRESS, 65535, [self.COTURN]))
        self.assertTrue(self.collect()[0]["complete"])
        self.sockets(("tcp", ADDRESS, 49152, [self.COTURN]), ("tcp", ADDRESS, 49151, [self.COTURN]), ("tcp", ADDRESS, 50000, [701]))
        result, states, _ = self.collect()
        self.assertEqual(states, {"turn-relay": "owner_unverified"})
        self.assertEqual(sorted(p["socket"]["port"] for p in result["problems"] if p["code"] == "unexpected_public_listener"),
                         [49151, 50000])
        self.assertIn("tcp [203.0.113.10]:50000", next(p["detail"] for p in result["problems"] if "owner" in p["code"]))

    def test_a_client_of_the_system_in_a_range_is_not_judged(self):
        """The time service of the system waits for an answer on a port that the kernel chose."""
        clock = 900
        self.members(self.COTURN)

        def client(host, observed, processes):
            self.assertEqual(set(processes), set(observed.pids), "The real check proves a client by its processes")
            return observed.pids == (clock,)

        with patch.object(listeners, "_network_client", side_effect=client):
            self.declare({**turn("turn-relay", addresses=["0.0.0.0"]), **turn("turn", addresses=["0.0.0.0"], port=49151)})
            self.sockets(("udp", "0.0.0.0", 49151, [clock]), ("udp", "0.0.0.0", 51234, [clock]), ("udp", "0.0.0.0", 51235, [self.COTURN]))
            result, states, codes = self.collect()
            self.assertEqual((states, codes), ({"turn": "absent", "turn-relay": "verified"}, ["external_listener_absent"]))
            self.assertEqual(result["host"]["network"]["external_listeners"][1]["open_ports"], 1)
            self.sockets(("udp", "0.0.0.0", 49151, [self.COTURN]), ("udp", "0.0.0.0", 51234, [clock]), ("udp", "0.0.0.0", 51236, [901]))
            result, states, codes = self.collect()
            self.assertEqual((states, codes), ({"turn": "verified", "turn-relay": "owner_unverified"}, ["external_listener_owner_unverified"]))
            self.assertIn("udp [0.0.0.0]:51236", result["problems"][0]["detail"])
            for order in ([clock], [901]), ([901], [clock]):
                rows = [("udp", "0.0.0.0", 51234 + number, pids) for number, pids in enumerate(order)]
                self.sockets(*rows, ("udp", "0.0.0.0", 51236, [self.COTURN]))
                result = self.collect()[0]
                self.assertEqual(result["host"]["network"]["external_listeners"][1]["open_ports"], 1, "Only the service's own port")

    def test_a_process_started_between_two_looks_belongs_to_its_service(self):
        self.declare(turn())
        self.members(self.COTURN)
        self.sockets(("tcp", ADDRESS, 5349, [self.COTURN]))
        look = ("ss", "-H", "-ltnp", "-4")
        original = self.host.run

        def run(args, **kwargs):
            if tuple(args) == look:
                self.members(self.COTURN, 702)
                self.host.outputs[look] = self.host.outputs[look].replace("fd=3)", 'fd=3),("program",pid=702,fd=3)')
            return original(args, **kwargs)

        with patch.object(self.host, "run", side_effect=run):
            self.assertTrue(self.collect()[0]["complete"])

    def test_a_failed_observation_hides_nothing(self):
        self.declare(turn())
        self.members(self.COTURN)
        self.sockets(("tcp", ADDRESS, 5349, [self.COTURN]))
        self.host.outputs[("ss", "-H", "-l", "-n", "-p", "-e", "-u", "-6")] = "incomplete\n"
        result, _, codes = self.collect()
        self.assertIsNone(result["host"]["network"]["external_listeners"])
        self.assertEqual(sorted(codes), ["external_listeners_unavailable", "unexpected_public_listener"])

    def test_the_time_limit_of_a_report_is_no_proof_against_a_service(self):
        self.declare(turn())
        self.sockets(("tcp", ADDRESS, 5349, [self.COTURN]))
        with patch.object(listeners, "process_members", side_effect=OperationTimeout("observation budget exhausted")), \
                self.assertRaises(OperationTimeout):
            external_listeners.observe(self.host, self.host.registry)

    def test_a_host_without_a_declaration_runs_no_further_command(self):
        self.collect()
        commands = list(self.host.commands)
        self.assertFalse(any("-e" in command for command in commands))
        self.host.commands.clear()
        self.declare({})
        self.collect()
        self.assertEqual(self.host.commands, commands)

    def test_every_instance_declares_for_the_whole_host(self):
        other = "30000000-0000-4000-8000-000000000004"
        entry = instance("abc-staging", "staging", other)
        entry["allocations"]["http_port"], entry["profile"]["domain"] = 8101, "staging.example.org"
        self.host.registry["instances"][other] = entry
        self.host.states[other] = {**self.host.states[INSTANCE_ID], "instance_id": other}
        self.declare(turn(), other)
        self.members(self.COTURN)
        self.sockets(("tcp", ADDRESS, 5349, [self.COTURN]))
        result, _, codes = self.collect()
        self.assertEqual([row["instance_id"] for row in result["host"]["network"]["external_listeners"]], [other])
        self.assertTrue(result["complete"])
        self.declare(turn(service="turnserver.service"))
        result, _, codes = self.collect()
        self.assertEqual({row["instance_id"]: row["state"] for row in result["host"]["network"]["external_listeners"]},
                         {INSTANCE_ID: "owner_unverified", other: "verified"}, "Two declarations that disagree cannot both be true")
        self.assertEqual(codes, ["external_listener_owner_unverified"])


class FeatureHostTests(unittest.TestCase):
    """Hosts with custom services: the report judges UDP there, too, and Foundry's own listeners keep their owner."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = FixtureHost(Path(temporary.name))

    def external(self, value, owners):
        registry = {"instances": {INSTANCE_ID: {"profile": {**feature_profile(), "external_listeners": value}}}}
        with patch.object(listeners, "observe_sockets", return_value=()), \
                patch.object(listeners, "process_members", side_effect=lambda host, unit: frozenset(owners.get(unit, ()))):
            observed = external_listeners.observe(self.host, registry)
            for service in owners:
                observed._read(service)
        return observed

    def findings(self, claims, sockets, external):
        return [(v["code"], v["transport"], v["port"]) for v in
                listeners.ownership_findings(claims, sockets, {"nginx": frozenset({9})}, edge_verified=True, external=external)]

    def observed(self, transport, port, *pids, address=ADDRESS):
        return listeners.ObservedSocket(listeners.SocketIdentity(transport, 4, address, port), pids)

    def test_udp_sockets_of_the_service_are_expected(self):
        external = self.external(TURN, {SERVICE: {7}})
        sockets = tuple(self.observed("udp", port, 7) for port in (3478, 49152, 60000, 65535))
        self.assertEqual(self.findings((), sockets, external), [])
        self.assertEqual(len(self.findings((), sockets, None)), 4)
        self.assertEqual(self.findings((), (self.observed("udp", 3479, 7), self.observed("udp", 50000, 8), self.observed("tcp", 3478, 7)), external),
                         [("unexpected_public_listener", "udp", 3479), ("unexpected_public_listener", "udp", 50000),
                          ("unexpected_public_listener", "tcp", 3478)])

    def test_a_declaration_never_covers_a_listener_of_foundry(self):
        claim = listeners.ListenerClaim(INSTANCE_ID, "relay", "ingress", 1, listeners.SocketIdentity("tcp", 4, ADDRESS, 5349), "nginx")
        external = self.external(turn(), {SERVICE: {7}})
        self.assertEqual(self.findings((claim,), (self.observed("tcp", 5349, 7),), external), [("listener_owner_unverified", "tcp", 5349)])
        self.assertEqual(self.findings((claim,), (self.observed("tcp", 5349, 9),), external), [])

    def test_declared_fixed_ports_are_reserved(self):
        value = {**turn(addresses=["0.0.0.0"], port=18000), **turn("turn-relay", transport="tcp", addresses=["0.0.0.0"]),
                 **turn("turn", port=18001)}
        claims = external_listeners.reservations([{**feature_profile(), "external_listeners": value}, instance()["profile"]])
        self.assertEqual([(claim.socket.address, claim.socket.port, claim.owner) for claim in claims], [("0.0.0.0", 18000, SERVICE)])
        endpoint, = listeners.allocate_private(INSTANCE_ID, ((c.UnitIdentity(INSTANCE_ID, "http", 1), "http"),), claims, ())
        self.assertEqual(endpoint.port, 18001, "UDP and a range leave the port free")
        with self.assertRaises(c.DeployError) as error:
            listeners.require_available((listeners.ListenerClaim(INSTANCE_ID, "relay", "ingress", 1,
                listeners.SocketIdentity("tcp", 4, ADDRESS, 18000), "nginx"),), claims, ())
        self.assertEqual(error.exception.code, "listener_conflict")


class ReleaseTests(FeatureWiringFixture):
    """An instance with custom services changes its profile with a release, so the declaration goes with it."""

    def release(self, version, external, copies=1):
        """Build with a changed profile, and ask with the registered one, as the client does."""
        registered = self.profile
        self.profile = {key: value for key, value in registered.items() if key != "external_listeners"}
        if external:
            self.profile["external_listeners"] = external
        self.build_archive(version=version, copies=copies)
        released, self.profile = self.profile, registered
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **arguments)
        result = self.request("activate", **arguments, plan_token=review["plan_token"])
        self.assertEqual(result["profile_update"], released)
        self.profile = released
        self.assertEqual(self.host.read_registry()["instances"][released["instance_id"]]["profile"], released)
        return review

    def first_release(self):
        """The first release and the first private port that no role uses yet."""
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **arguments)
        self.request("activate", **arguments, plan_token=review["plan_token"])
        return review, max(endpoint["port"] for endpoint in review["endpoints"]) + 1

    def test_a_release_reviews_and_registers_the_declaration_and_a_rollback_restores_the_former(self):
        first, port = self.first_release()
        self.assertNotIn("external_listeners", first)
        target = self.version
        game = {"game": {"service": "game.service", "transport": "tcp", "addresses": ["0.0.0.0"], "port": port}}
        review = self.release("20261115T000000Z-abcdef12", game)
        self.assertEqual(review["external_listeners"], [
            f"A report accepts tcp [0.0.0.0]:{port} (game) while only game.service holds it. "
            "Foundry does not start, stop, configure or firewall that service."])
        unchanged = self.release("20261116T000000Z-abcdef12", game)
        self.assertNotIn("external_listeners", unchanged)
        arguments = {"target": target, "expected_current": self.version, "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **arguments)
        self.assertEqual(review["external_listeners"], [f"A report no longer accepts tcp [0.0.0.0]:{port} (game) of game.service."])
        result = self.request("rollback", **arguments, plan_token=review["plan_token"])
        self.assertNotIn("external_listeners", result["profile_update"])

    def test_a_new_copy_leaves_the_declared_port_to_its_service(self):
        first, port = self.first_release()
        used = {endpoint["port"] for endpoint in first["endpoints"]}
        for day, declared, expected in ((15, port, port + 1), (16, None, port)):
            with self.subTest(declared=declared):
                game = declared and {"game": {"service": "game.service", "transport": "tcp", "addresses": ["0.0.0.0"], "port": declared}}
                registered = self.profile
                self.profile = {**registered, **({"external_listeners": game} if game else {})}
                self.build_archive(version=f"202611{day}T000000Z-abcdef12", copies=2)
                self.profile = registered
                review = self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                                      operation_id=str(uuid.uuid4()))
                self.assertEqual({endpoint["port"] for endpoint in review["endpoints"]} - used, {expected})

    def test_the_report_of_the_instance_accepts_the_declared_service_too(self):
        self.first_release()
        pid, original, members = 4321, self.host.run, listeners.process_members

        def run(args, **kwargs):
            result = original(args, **kwargs)
            if args[0] == "ss" and "-4" in args and "-Hxlpn" not in args:
                row = f'UNCONN 0 0 {ADDRESS}:27015 0.0.0.0:* users:(("game",pid={pid},fd=3)) ino:77 sk:1'
                result.stdout = "\n".join(filter(None, (result.stdout, row)))
            return result

        def observe():
            with patch.object(self.host, "run", side_effect=run), \
                    patch.object(listeners, "process_members", side_effect=lambda host, unit:
                                 frozenset({pid}) if unit == "game.service" else members(host, unit)):
                result = report.collect_report(self.host)
            return (result["host"]["network"]["external_listeners"],
                    [(value["transport"], value["port"]) for value in result["projects"][0]["instances"][0]["network"]["unexpected_exposure"]],
                    sorted(value["socket"]["transport"] for value in result["problems"] if value["code"] == "unexpected_public_listener"))

        sockets = [("tcp", 27015), ("udp", 27015)]
        self.assertEqual(observe(), ([], sockets, ["tcp", "udp"]))
        self.release("20261115T000000Z-abcdef12", {f"game-{transport}": {"service": "game.service", "transport": transport,
                     "addresses": [ADDRESS], "port": port} for transport, port in sockets})
        rows, unexpected, problems = observe()
        self.assertEqual(([row["state"] for row in rows], unexpected, problems), (["verified", "verified"], [], []))


if __name__ == "__main__":
    unittest.main()
