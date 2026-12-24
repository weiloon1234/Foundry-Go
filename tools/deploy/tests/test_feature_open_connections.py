"""A client of any site can keep a connection open for hours. Every old nginx worker then stays, with its old routes."""
from contextlib import redirect_stderr
import io
import json
import re
import shutil
from types import SimpleNamespace
import uuid
from unittest.mock import Mock, patch

from test_feature_reconcile import CORRECTED, FAILED, LIVE, TOKEN, PowerLoss, ReconcileFixture, failing
from test_feature_wiring import c, edge, feature_network, lifecycle, listeners, release, services
from timing_support import SteppingClock

OTHER_SITE = 18000  # The backend of a site that Foundry does not own. It is also the first address it would hand out.


class OpenConnectionTests(ReconcileFixture):
    """No operation waits for that client, and nothing starts where one of those workers can still send a request."""

    def setUp(self):
        super().setUp()
        self.host.owned_write(self.host.paths.p("/etc/nginx/sites-available/other.conf"),
                              f"server {{ listen 8080; location / {{ proxy_pass http://127.0.0.1:{OTHER_SITE}; }} }}\n")
        self.host.open_connection = True
        self.routes = {self.host.worker: {OTHER_SITE}}
        self.enterContext(patch.object(self.host, "run", side_effect=self.command_and_record(self.host.run)))
        self.enterContext(patch.object(self.host, "start", side_effect=self.start_and_check(self.host.start)))
        self.waiting = Mock(side_effect=AssertionError("waited for a client of another site"))
        self.enterContext(patch.object(listeners, "time", SimpleNamespace(monotonic=self.clock.monotonic, sleep=self.waiting)))

    def command_and_record(self, run):
        def command(args, **options):
            result = run(args, **options)
            if list(args)[:2] == ["systemctl", "reload"]:
                self.routes[self.host.worker] = self.routed()
            return result
        return command

    def start_and_check(self, start):
        def checked(unit):
            start(unit)
            _, inventory, name = self.host.running[unit]
            own = {e.port for e in inventory.resolution.endpoints if (e.role, e.ordinal) == (name.role, name.ordinal)}
            for worker in (*self.host.old_workers, self.host.worker):
                self.assertFalse(own & self.routes[worker], f"{unit} started where nginx worker {worker} still sends requests")
        return checked

    def routed(self):
        """The backends of a worker that starts now. Read from the files, apart from the code under test."""
        ports = set()
        for text in self.host.nginx_config().split("# configuration file ")[1:]:
            gate = re.search(r"include (/run/foundry/edge/[^/]+)/http-open", text)
            if gate is None or list(self.host.paths.p(gate[1]).glob("http-open*.conf")):
                ports |= {int(port) for port in re.findall(r"proxy_pass (?:http://)?127\.0\.0\.1:(\d+)", text)}
        return ports

    def inventory(self):
        return lifecycle.load(self.host, self.registered())[2]

    def addresses(self):
        return {(e.role, e.ordinal): e.port for e in self.inventory().resolution.endpoints}

    def test_every_operation_passes_beside_an_open_connection(self):
        self.live(public=True, copies=2, worker=False)
        self.build(CORRECTED, public=True, copies=2, scheduler=False)
        for name, status, operation in (
                ("deploy", "healthy", self.deploy),
                ("rollback", "healthy", lambda: self.rollback(LIVE)),
                ("changed setting", "healthy", lambda: self.configure(TOKEN, "changed")),
                ("restart of one public copy", "healthy", lambda: self.request("restart", role="relay", copy=2)),
                ("restart of HTTP", "healthy", lambda: self.request("restart", role="http")),
                ("restart", "healthy", lambda: self.request("restart")),
                ("maintenance", "healthy", lambda: self.request("down", confirm=True)),
                ("end of maintenance", "healthy", lambda: self.request("up", confirm=True)),
                ("stop of one public copy", "degraded", lambda: self.request("stop", role="relay", copy=1)),
                ("start of one public copy", "healthy", lambda: self.request("restart", role="relay", copy=1)),
                ("stop", "stopped", lambda: self.request("stop")),
                ("start", "healthy", lambda: self.request("restart"))):
            workers = len(self.host.old_workers)
            try:
                operation()
            except c.DeployError as error:
                self.fail(f"{name}: {error.code}: {error.detail}")
            self.assertEqual(self.state()["status"], status, name)
            self.assertGreater(len(self.host.old_workers), workers, name)
            if status == "healthy" and name != "maintenance":
                self.assertEqual(set(self.host.running), set(self.inventory().units.values()), name)
                self.assertLessEqual(set(self.addresses().values()), self.routes[self.host.worker], name)
        self.assertNotIn(OTHER_SITE, self.addresses().values())

    def test_a_role_that_nginx_never_routes_to_keeps_its_address(self):
        self.live()
        before = self.addresses()
        for action, arguments in (("restart", {"role": "relay"}), ("down", {"confirm": True}), ("up", {"confirm": True})):
            self.request(action, **arguments)
            self.assertEqual(self.addresses(), before, action)
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def server_restart(self):
        """A new kernel boot. A client connects to the other site before the instance has started."""
        self.host.running.clear()
        self.host.old_workers.clear()
        shutil.rmtree(self.host.paths.p(edge.RUNTIME) / self.profile["instance_id"])
        shutil.rmtree(self.store().runtime)
        self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), str(uuid.uuid4()))
        feature_network.prepare_boot(self.host)
        self.host.worker += 1
        self.routes[self.host.worker] = self.routed()
        self.assertEqual(self.routes[self.host.worker], {OTHER_SITE})

    def start_units(self):
        inventory = self.inventory()
        for name in inventory.start_order(services.enabled_units(self.host, inventory.units)):
            self.host.start(inventory.units[name])

    def test_an_instance_starts_after_a_server_restart_and_only_a_second_start_by_hand_has_to_wait(self):
        self.live(public=True)
        before = self.addresses()
        coordinator, opener = services.admission_units(self.profile["instance_id"])
        self.server_restart()
        self.run_coordinator(coordinator)
        self.start_units()
        self.run_coordinator(opener)
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.assertEqual(self.addresses(), before)
        self.assertEqual(self.routes[self.host.worker], {OTHER_SITE, *before.values()})
        # The same record starts again without a new kernel boot, and a client of the first start is still connected.
        lifecycle.stop_units(self.host, self.inventory())
        clock = SteppingClock(self.clock.monotonic())
        with patch.object(listeners, "time", clock):
            self.run_coordinator(coordinator, refusal="network_old_workers")
        self.assertGreaterEqual(clock.monotonic() - self.clock.monotonic(), 10)
        self.assertFalse((self.store().runtime / "boot.json").exists())
        self.host.old_workers.clear()
        self.host.open_connection = False
        self.run_coordinator(coordinator)
        self.start_units()
        self.run_coordinator(opener)
        self.assertEqual(self.routes[self.host.worker], {OTHER_SITE, *before.values()})

    def test_a_stopped_unit_that_is_started_by_hand_is_refused(self):
        self.live(public=True)
        inventory, exposed = self.inventory(), set(self.addresses().values())
        self.assertEqual(self.request("stop")["status"], "stopped")
        evidence = self.store().boot_closure()
        self.assertEqual(set(evidence.units), set(inventory.units))
        self.assertFalse(exposed & {e.port for e in evidence.endpoints})
        self.host.shared_prepared.add((inventory.profile.instance_id, inventory.topology.sha256))
        for role in ("http", "relay"):
            unit, output = inventory.units[inventory.identity(role)], io.StringIO()
            self.host.run(["systemctl", "enable", unit])
            with self.subTest(role), redirect_stderr(output), self.assertRaises(c.DeployError):
                self.host.run(["systemctl", "start", unit])
            self.assertEqual(output.getvalue(), "feature_runtime_refused: admit: admission_boot_required\n")
        self.assertFalse(self.host.running)

    def test_a_worker_that_somebody_else_started_during_a_stop_is_not_forgotten(self):
        self.host.open_connection = False
        self.live(public=True)
        relay, withdraw = self.addresses()["relay", 1], edge.withdraw
        def reloaded_before(*arguments):
            self.host.run(["systemctl", "reload", "nginx"])  # Certbot after a renewal, just before the routes go.
            self.host.open_connection = True  # A client connects to that worker and stays.
            return withdraw(*arguments)
        with patch.object(edge, "withdraw", side_effect=reloaded_before):
            self.assertEqual(self.request("stop")["status"], "stopped")
        self.assertIn(relay, self.routes[self.host.old_workers[-1]])
        self.assertNotIn(relay, {e.port for e in self.store().boot_closure().endpoints})

    def test_a_failure_after_the_public_opening_is_closed_and_reconciled(self):
        self.live(public=True)
        self.build(FAILED, public=True)
        self.failed_deploy(failing(release, "finish"))
        self.assertEqual(self.owner(), "closed")
        self.reconcile(FAILED)
        self.build(CORRECTED, public=True)
        self.assertEqual(self.deploy()["status"], "healthy")

    def test_an_operation_killed_after_the_public_opening_is_reconciled(self):
        self.live(public=True)
        self.build(FAILED, public=True)
        with failing(release, "finish", error=PowerLoss()), redirect_stderr(io.StringIO()), self.assertRaises(PowerLoss):
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})
        self.assertLessEqual(set(self.addresses().values()), self.routes[self.host.worker])
        self.reconcile(FAILED)
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_a_server_that_older_tools_left_blocked_is_released_while_the_client_stays(self):
        self.live(public=True)
        self.build(FAILED, public=True)
        # They refused the deploy, its cleanup and every reconcile, and recorded the routes of all sites.
        with patch.object(feature_network, "close", side_effect=c.DeployError("network_old_workers", "Injected.")), \
                redirect_stderr(io.StringIO()):
            self.refused("network_old_workers", "activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
            self.refused("network_old_workers", "reconcile", confirm=True)
        withdrawal = self.host.paths.p(f"/var/lib/foundry/network/{self.profile['instance_id']}/withdrawal.json")
        self.host.owned_write(withdrawal, json.dumps({**c.read_json(withdrawal), "references": [["127.0.0.1", OTHER_SITE]]}), mode=0o600)
        self.assertEqual((self.owner(), self.running()), ("pending", set()))
        self.reconcile(FAILED, unfinished=True)
        self.build(CORRECTED, public=True)
        self.assertEqual(self.deploy()["status"], "healthy")


if __name__ == "__main__":
    import unittest
    unittest.main()
