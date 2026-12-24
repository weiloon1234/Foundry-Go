"""Exercise the network owner through the lifecycle seam, without host effects."""
from dataclasses import replace
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, patch

import network_seam_fixture as fixture
from network_seam_fixture import c, BOOT, OPERATION, DIGEST
from host import Host, Paths
import certificates
import edge
from edge import retain_global_references, retained_references, upstream_references, withdraw
import firewall
import listeners
from timing_support import ManualClock


class FeatureAdapterTests(unittest.TestCase):
    def setUp(self):
        self.admission, self.services, self.seam = self.enterContext(fixture.owners())
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = Host(Paths(Path(temporary.name)))
        self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), BOOT)
        self.entry, self.old, self.current, self.transition, self.store = fixture.build(self.host)
        self.instance = self.current.profile.instance_id
        self.registry = {"instances": {self.instance: self.entry}}
        self.host.read_registry = Mock(side_effect=lambda: self.registry)
        self.host.run = Mock(side_effect=self.command)
        self.running = False
        self.manager_override = {}
        # With an open connection the worker of the old routes outlives every reload.
        self.workers, self.open_connection = [(91, 101)], False
        self.enterContext(patch.object(edge, "_worker_identities", side_effect=lambda host: tuple(self.workers)))
        self.retain = self.enterContext(patch.object(edge, "retain_global_references", return_value=()))
        self.references = self.enterContext(patch.object(edge, "upstream_references", return_value=()))
        self.captured = self.enterContext(patch.object(edge, "captured_references", return_value=()))
        self.exposed = self.enterContext(patch.object(edge, "retained_references", return_value=()))
        self.sockets = self.enterContext(patch.object(listeners, "observe_sockets", return_value=()))
        self.enterContext(patch.object(listeners, "process_members", side_effect=lambda host, unit: frozenset({91}) if unit == "nginx.service" else frozenset({self.pid(unit)})))
        self.fw = firewall.FirewallObservation(self.instance, BOOT, True, DIGEST, (8554,), tuple(cl.socket for cl in listeners.public_claims(self.current.profile)))
        self.enterContext(patch.object(firewall, "withdraw", return_value=self.fw))
        self.enterContext(patch.object(firewall, "observe", side_effect=lambda *a, **kw: replace(self.fw, closed=not kw.get("opened", False))))
        def withdraw(host, instance, roles):
            replaced = tuple(self.workers)
            if not self.open_connection:
                self.workers = [(self.workers[0][0] + 1, self.workers[0][1] + 1)]
            return edge.EdgeObservation(instance, BOOT, tuple(roles), True, DIGEST, tuple(self.workers), replaced)
        self.withdraw = self.enterContext(patch.object(edge, "withdraw", side_effect=withdraw))
        self.enterContext(patch.object(edge, "observe_projection", side_effect=lambda host, instance, roles, **kw:
            edge.EdgeObservation(instance, BOOT, tuple(roles), not kw.get("expected"), DIGEST, tuple(self.workers))))
        self.site = self.host.paths.p("/etc/nginx/sites-available/foundry-" + self.entry["name"] + ".conf")
        self.host.owned_write(self.site, listeners._feature_projection(self.entry, self.old.topology, self.old.profile, self.old.resolution.endpoints)["http"])
        enabled = self.host.paths.p("/etc/nginx/sites-enabled/" + self.site.name)
        enabled.parent.mkdir(parents=True)
        enabled.symlink_to(self.site)

    def pid(self, unit):
        return 100 + list(self.current.units.values()).index(unit)

    def command(self, args, **kwargs):
        if args[:2] == ["systemctl", "is-enabled"]:
            return subprocess.CompletedProcess(args, 0, "enabled\n", "")
        self.assertEqual(args[:2], ["systemctl", "show"])
        unit = args[2]
        values = {"Id": unit, "LoadState": "loaded", "ActiveState": "active" if self.running else "inactive",
                  "MainPID": str(self.pid(unit)) if self.running else "0", "ControlPID": "0", "ControlGroup": "", "Job": "",
                  "InvocationID": format(self.pid(unit), "032x")}
        values.update(self.manager_override)
        return subprocess.CompletedProcess(args, 0, "\n".join(k + "=" + v for k, v in values.items()), "")

    def close(self, **options):
        return self.seam.close(self.host, self.entry, self.transition, self.current.resolution, self.current.units, **options)

    def start(self, *, committed=False):
        evidence = self.close()
        self.store.record_boot_closure(evidence)
        def proc(pid, invocation):
            root = self.host.paths.p(f"/proc/{pid}")
            root.mkdir(parents=True, exist_ok=True)
            (root / "stat").write_text(str(pid) + " (fixture) " + " ".join(["S"] + ["0"] * 18 + ["42"]))
            (root / "environ").write_bytes(b"INVOCATION_ID=" + invocation.encode() + b"\0")
            return c.ProcessIdentity(pid, 42, invocation)
        executor = proc(80, "e" * 32)
        permit_id = "00000000-0000-4000-8000-000000000008"
        if committed:
            self.store.record_operation(fixture.attempt("succeeded"))
            self.store.commit()
        else:
            self.store.issue_permit(c.ValidationPermit(permit_id, OPERATION, BOOT, self.current.resolution.id, evidence.id,
                                   executor, tuple(s.identity for s in self.current.specs.values())), evidence)
            self.host.owned_write(self.store.runtime / "active-permit", permit_id, mode=0o600)
        for role, unit in self.current.units.items():
            process = proc(self.pid(unit), format(self.pid(unit), "032x"))
            invocation = c.HelperInvocation(BOOT, self.current.specs[role].identity, process, DIGEST,
                            c.canonical_digest(c.record_document(self.current.specs[role])), self.current.resolution.id, 1, None)
            self.store.admit(invocation, permit_id=None if committed else permit_id)
        self.running = True
        private = tuple(listeners.ObservedSocket(cl.socket, (self.pid(self.current.units[self.current.identity(cl.role, cl.ordinal)]),))
                        for cl in listeners.private_claims(self.instance, self.current.resolution, self.current.topology))
        public = tuple(listeners.ObservedSocket(cl.socket, (91,)) for cl in listeners.public_claims(self.current.profile))
        # Unrelated host HTTP and other app sockets must not be mistaken for this instance's listeners.
        self.sockets.return_value = (*private, *public, listeners.ObservedSocket(listeners.SocketIdentity("tcp", 4, "0.0.0.0", 80), (91,)))
        self.enterContext(patch.object(self.services, "wait_ready_set", return_value=True))
        self.enterContext(patch.object(certificates, "ensure_hostnames"))
        self.enterContext(patch.object(edge, "open_runtime", side_effect=lambda *a, **kw: (kw["authorize"](), kw["authorize"]())))
        self.enterContext(patch.object(firewall, "open_runtime", side_effect=lambda *a, **kw: (kw["authorize"](), kw["authorize"]())))
        return evidence

    def test_allocate_is_read_only_and_reserves_every_history_and_live_reference(self):
        self.references.return_value = (listeners.SocketIdentity("tcp", 4, "127.0.0.1", 18004),)
        self.captured.return_value = (listeners.SocketIdentity("tcp", 4, "127.0.0.1", 18006),)
        before = {p: p.read_bytes() for p in self.host.paths.root.rglob("*") if p.is_file()}
        endpoints, projection = self.seam.allocate(self.host, self.entry, self.current.topology, self.current.profile, OPERATION)
        self.assertEqual([e.port for e in endpoints], [18005, 18007])
        self.references.assert_called_once_with(self.host)  # Also what a closed site names.
        self.assertEqual(projection, c.canonical_digest(listeners._feature_projection(self.entry, self.current.topology, self.current.profile, endpoints)))
        self.assertEqual(before, {p: p.read_bytes() for p in self.host.paths.root.rglob("*") if p.is_file()})
        self.retain.assert_not_called()
        self.host.run.assert_not_called()

    def test_lane_a_close_returns_complete_exact_transition_evidence(self):
        evidence = self.close()
        self.assertIs(evidence.stage, c.ClosureStage.APPLICATION_CLOSED)
        self.assertEqual(set(evidence.units), set(self.transition.affected_units))
        self.assertEqual(set(evidence.endpoints), set((*self.old.resolution.endpoints, *self.current.resolution.endpoints)))
        self.assertEqual(evidence.operation_id, OPERATION)
        self.assertEqual(evidence.old_resolution_id, self.old.resolution.id)
        self.assertIsNotNone(evidence.backend_exit_sha256)
        self.assertIsNotNone(evidence.old_reference_isolation_sha256)
        self.assertNotIn("proxy_pass", self.site.read_text())

    def test_wrong_scope_plan_or_unit_map_refuses(self):
        for request in (replace(self.transition, plan_sha256=DIGEST), replace(self.transition, affected_units=self.transition.affected_units[:1])):
            with self.assertRaises(c.DeployError):
                self.seam.close(self.host, self.entry, request, self.current.resolution, self.current.units)
        with self.assertRaises(c.DeployError):
            self.seam.close(self.host, self.entry, self.transition, self.current.resolution, {self.current.identity("http"): "foreign.service"})
        self.withdraw.assert_not_called()

    def test_pre_stop_withdrawal_then_repeated_closure_rechecks_exit_without_effects(self):
        self.running = True
        with self.assertRaises(c.DeployError) as alive:
            self.close()
        self.assertEqual(alive.exception.code, "network_backend_alive")
        self.running = False
        with patch.object(self.host, "owned_write", side_effect=AssertionError("repeat write")), \
                patch.object(firewall, "withdraw", side_effect=AssertionError("repeat firewall mutation")), \
                patch.object(edge, "withdraw", side_effect=AssertionError("repeat nginx reload")), \
                patch.object(edge, "retain_global_references", side_effect=AssertionError("repeat reference mutation")):
            first = self.close()
            before = self.host.run.call_count
            # The lifecycle owner can now have persisted closure_id on this same transition.
            self.transition = replace(self.transition, closure_id=first.id)
            second = self.close()
            self.assertGreater(self.host.run.call_count, before)
            self.assertEqual(replace(first, id=second.id, observed_at=second.observed_at), second)
            self.running = True
            with self.assertRaises(c.DeployError) as restarted:
                self.close()
            self.assertEqual(restarted.exception.code, "network_backend_alive")

    def test_reopened_http_invalidates_the_withdrawal_observation(self):
        self.close()
        self.host.owned_write(self.site, listeners._feature_projection(self.entry, self.current.topology,
                             self.current.profile, self.current.resolution.endpoints)["http"])
        self.withdraw.reset_mock()
        self.close()
        self.withdraw.assert_called_once()
        self.assertNotIn("proxy_pass", self.site.read_text())

    def test_interrupted_reclosure_cannot_forget_new_retiring_workers(self):
        self.close()
        path = self.host.paths.p(f"/var/lib/foundry/network/{self.instance}/withdrawal.json")
        # Reopen the candidate route in the same transition. Its worker retains
        # an upstream that disappears from nginx -T after the following reload.
        self.host.owned_write(self.site, listeners._feature_projection(self.entry, self.current.topology,
                             self.current.profile, self.current.resolution.endpoints)["http"])
        self.exposed.return_value = self.current.resolution.endpoints
        retiring = (201, 301)
        self.workers = [retiring]
        reloaded = []
        def withdraw(host, instance, roles):
            reloaded.append(json.loads(path.read_text()))
            self.workers = [retiring, (201 + len(reloaded), 301 + len(reloaded))]
            return edge.EdgeObservation(instance, BOOT, tuple(roles), True, DIGEST, tuple(self.workers))
        self.withdraw.side_effect = withdraw
        write = self.host.owned_write
        def crash_after_reload(target, content, **kwargs):
            if target == path and reloaded:
                raise KeyboardInterrupt("crash before withdrawal completion is persisted")
            return write(target, content, **kwargs)
        with patch.object(self.host, "owned_write", side_effect=crash_after_reload), self.assertRaises(KeyboardInterrupt):
            self.close()
        # Both projections now look closed, but the retiring worker is alive.
        self.assertNotIn("proxy_pass", self.site.read_text())
        self.withdraw.reset_mock()
        with patch("time.monotonic", side_effect=(0, 11)), self.assertRaises(c.DeployError) as raised:
            self.close()
        self.assertEqual(raised.exception.code, "network_old_workers")
        self.withdraw.assert_called_once()  # Incomplete attempts cannot take the fast path.
        for before_reload in reloaded:
            self.assertEqual(before_reload["state"], "in_progress")
            self.assertIn(list(retiring), before_reload["workers"])
        receipt = json.loads(path.read_text())
        self.assertIn(list(retiring), receipt["workers"])
        self.assertEqual(receipt["state"], "complete")
        self.workers = [self.workers[-1]]  # Only after the retiring generation exits.
        self.withdraw.reset_mock()
        self.assertIs(self.close().stage, c.ClosureStage.APPLICATION_CLOSED)
        self.withdraw.assert_not_called()

    def test_withdrawal_intent_must_be_durable_before_any_effect(self):
        path = self.host.paths.p(f"/var/lib/foundry/network/{self.instance}/withdrawal.json")
        def failed_write(target, content, **kwargs):
            self.assertEqual(target, path)
            receipt = json.loads(content)
            self.assertEqual(receipt["state"], "in_progress")
            self.assertEqual(receipt["workers"], [list(worker) for worker in self.workers])
            raise OSError("receipt fsync failed")
        before = self.site.read_bytes()
        with patch.object(self.host, "owned_write", side_effect=failed_write), \
                patch.object(firewall, "withdraw") as fw, self.assertRaises(OSError):
            self.close()
        fw.assert_not_called()
        self.retain.assert_not_called()
        self.withdraw.assert_not_called()
        self.assertEqual(self.site.read_bytes(), before)

    def test_legacy_receipt_requires_a_new_withdrawal_attempt(self):
        self.close()
        path = self.host.paths.p(f"/var/lib/foundry/network/{self.instance}/withdrawal.json")
        previous = json.loads(path.read_text())
        previous.pop("state", None)
        self.host.owned_write(path, json.dumps(previous), mode=0o600)
        self.withdraw.reset_mock()
        self.assertIs(self.close().stage, c.ClosureStage.APPLICATION_CLOSED)
        self.withdraw.assert_called_once()
        self.assertEqual(json.loads(path.read_text())["state"], "complete")

    def test_reference_adoption_workers_are_persisted_before_route_withdrawal(self):
        path = self.host.paths.p(f"/var/lib/foundry/network/{self.instance}/withdrawal.json")
        original = tuple(self.workers)
        def retain(host):
            self.workers = [(151, 251)]
            return ()
        self.retain.side_effect = retain
        withdraw = self.withdraw.side_effect
        def observe_intent_then_withdraw(host, instance, roles):
            receipt = json.loads(path.read_text())
            self.assertEqual(receipt["state"], "in_progress")
            self.assertEqual({tuple(worker) for worker in receipt["workers"]}, {*original, *self.workers})
            return withdraw(host, instance, roles)
        self.withdraw.side_effect = observe_intent_then_withdraw
        self.assertIs(self.close().stage, c.ClosureStage.APPLICATION_CLOSED)

    def test_not_yet_installed_units_can_prove_closure_without_runtime_state(self):
        self.manager_override = {"LoadState": "not-found"}
        self.assertIs(self.close().stage, c.ClosureStage.APPLICATION_CLOSED)

    def test_jobs_control_processes_and_cgroup_descendants_refuse_closure(self):
        for override in ({"Job": "17"}, {"ControlPID": "8"}, {"MainPID": "9"}, {"LoadState": "not-found", "ControlGroup": "/system.slice/missing.service"}, {"ActiveState": "activating"}):
            self.manager_override = override
            with self.subTest(override=override), self.assertRaises(c.DeployError):
                self.close()
        self.manager_override = {"ControlGroup": "/system.slice/fixture.service"}
        path = self.host.paths.p("/sys/fs/cgroup/system.slice/fixture.service/child/cgroup.procs")
        path.parent.mkdir(parents=True)
        path.write_text("123\n")
        with self.assertRaises(c.DeployError):
            self.close()

    def test_old_references_or_listener_reuse_cannot_produce_complete_closure(self):
        endpoint = self.current.resolution.endpoints[-1]
        socket = listeners.SocketIdentity("tcp", 4, endpoint.address, endpoint.port)
        self.references.return_value = (socket,)
        with self.assertRaises(c.DeployError) as raised:
            self.close()
        self.assertEqual(raised.exception.code, "old_backend_reference")
        self.references.return_value = ()
        self.sockets.return_value = (listeners.ObservedSocket(socket, (99,)),)
        with self.assertRaises(c.DeployError):
            self.close()

    def upstream(self, endpoint):
        return listeners.SocketIdentity("tcp", 4, endpoint.address, endpoint.port)

    def test_a_start_where_an_old_worker_still_routes_waits_and_then_refuses(self):
        self.open_connection = True
        endpoints = self.current.resolution.endpoints
        for name, exposed, captured in (("an earlier exposure of this instance", endpoints, ()),
                                        ("an earlier upstream of any site", (), (self.upstream(endpoints[-1]),))):
            with self.subTest(name):
                self.exposed.return_value, self.captured.return_value = exposed, captured
                with patch("time.monotonic", side_effect=(0, 9, 11)), patch("time.sleep") as wait, \
                        self.assertRaises(c.DeployError) as raised:
                    self.close()
                self.assertEqual(raised.exception.code, "network_old_workers")
                wait.assert_called_once()
        with patch("time.sleep", side_effect=lambda seconds: setattr(self, "workers", [(92, 102)])):
            evidence = self.close()
        self.assertEqual(set(evidence.endpoints), {*self.old.resolution.endpoints, *endpoints})

    def test_an_old_worker_does_not_hold_up_a_start_on_an_address_it_never_knew(self):
        self.open_connection = True
        self.exposed.return_value = self.old.resolution.endpoints
        self.captured.return_value = tuple(self.upstream(e) for e in self.old.resolution.endpoints)
        with patch("time.sleep", side_effect=AssertionError("waited for another site")):
            evidence = self.close()
        self.assertIs(evidence.stage, c.ClosureStage.APPLICATION_CLOSED)
        self.assertEqual(set(evidence.endpoints), {*self.old.resolution.endpoints, *self.current.resolution.endpoints})

    def test_a_stop_never_waits_and_leaves_an_address_out_that_an_old_worker_still_routes(self):
        self.open_connection = True
        self.exposed.return_value = self.current.resolution.endpoints[:1]
        with patch("time.sleep", side_effect=AssertionError("waited for another site")):
            evidence = self.close(cleanup=True)
        self.assertIs(evidence.stage, c.ClosureStage.APPLICATION_CLOSED)
        self.assertEqual(set(evidence.units), set(self.transition.affected_units))
        self.assertEqual(set(evidence.endpoints), {*self.old.resolution.endpoints, *self.current.resolution.endpoints[1:]})
        # Neither a start by systemd nor a public opening can rely on it.
        self.store.record_boot_closure(evidence)
        http, relay = (self.current.identity(role) for role in ("http", "relay"))
        with self.assertRaises(c.DeployError) as refused:
            self.store.require_boot_scope(evidence, BOOT, self.current.resolution, http, None)
        self.assertEqual(refused.exception.code, "admission_boot_required")
        self.store.require_boot_scope(evidence, BOOT, self.current.resolution, relay, None)
        with self.assertRaises(c.DeployError) as refused:
            listeners.feature_open(self.host, self.entry, self.current.resolution, evidence)
        self.assertEqual(refused.exception.code, "network_selection")
        # The worker has gone: the next proof is complete.
        self.workers = [(92, 102)]
        self.assertEqual(set(self.close(cleanup=True).endpoints), {*self.old.resolution.endpoints, *self.current.resolution.endpoints})

    def test_a_stop_still_proves_that_every_process_has_ended(self):
        self.running = True
        with self.assertRaises(c.DeployError) as alive:
            self.close(cleanup=True)
        self.assertEqual(alive.exception.code, "network_backend_alive")

    def test_same_resolution_restart_requires_fresh_drain_and_exit_proof(self):
        self.transition = replace(self.transition, old_resolution_id=self.current.resolution.id)
        evidence = self.close()
        self.assertEqual(evidence.old_resolution_id, evidence.candidate_resolution_id)
        self.assertIs(evidence.stage, c.ClosureStage.APPLICATION_CLOSED)

    def test_foreign_public_claim_or_unstarted_legacy_http_reservation_is_not_reused(self):
        self.registry["instances"]["00000000-0000-4000-8000-000000000099"] = {
            "name": "legacy-production", "profile": {"schema": 2, "instance_id": "00000000-0000-4000-8000-000000000099"},
            "allocations": {"http_port": 18004}}
        endpoints, _ = self.seam.allocate(self.host, self.entry, self.current.topology, self.current.profile, OPERATION)
        self.assertEqual([e.port for e in endpoints], [18005, 18006])
        self.sockets.return_value = (listeners.ObservedSocket(listeners.public_claims(self.current.profile)[0].socket, (999,)),)
        with self.assertRaises(c.DeployError):
            self.seam.allocate(self.host, self.entry, self.current.topology, self.current.profile, OPERATION)

    def test_pending_live_permit_opens_only_selected_observed_sockets(self):
        evidence = self.start()
        with patch.object(certificates, "verify_network_postcondition") as tls:
            self.assertIs(listeners.feature_open(self.host, self.entry, self.current.resolution, evidence), True)
            self.seam.open_public(self.host, self.entry, self.current.resolution, evidence)
            tls.assert_not_called()

    def opening_events(self, evidence, *, age, slow=None, unready=None):
        """Open with a set that was proved age seconds ago. Each step takes 3 seconds, a slow one 6."""
        events, clock = [], ManualClock()
        def ready(host, inventory, names, deadline, *, retained=False):
            self.assertEqual(set(names), set(self.current.units))
            events.append("recheck" if retained else "watch")
            return len(events) != unready
        def step(name):
            events.append(name)
            clock.advance(6 if name == slow else 3)
        def opening(name):
            def run(*args, authorize, **kwargs):
                authorize()
                step(name)
                authorize()
            return run
        with patch.object(listeners, "time", clock), \
                patch.object(self.services, "wait_ready_set", side_effect=ready), \
                patch.object(certificates, "ensure_hostnames", side_effect=lambda *_, **__: step("certificate")), \
                patch.object(edge, "open_runtime", side_effect=opening("routes")), \
                patch.object(firewall, "open_runtime", side_effect=opening("firewall")), \
                patch.object(firewall, "withdraw") as closing:
            proved_at = None if age is None else clock.monotonic() - age
            if unready is None:
                self.seam.open_public(self.host, self.entry, self.current.resolution, evidence, proved_at=proved_at)
                closing.assert_not_called()
            else:
                with self.assertRaises(c.DeployError) as caught:
                    self.seam.open_public(self.host, self.entry, self.current.resolution, evidence, proved_at=proved_at)
                self.assertEqual(caught.exception.code, "network_readiness")
                closing.assert_called_once()
        return events

    def test_opening_rechecks_a_proved_set_and_watches_it_again_under_public_traffic(self):
        evidence = self.start()
        steps = ["recheck", "certificate", "recheck", "routes", "recheck", "recheck", "firewall", "recheck", "watch"]
        self.assertEqual(self.opening_events(evidence, age=5), steps)
        for unready in (1, 3, 6, len(steps)):
            with self.subTest(unready=unready):
                self.assertEqual(self.opening_events(evidence, age=5, unready=unready), steps[:unready])

    def test_opening_watches_a_set_again_that_was_not_seen_ready_within_the_window(self):
        evidence = self.start()
        for age, slow, watched in ((None, None, 0), (6, None, 0), (0, "certificate", 2), (0, "routes", 4)):
            with self.subTest(age=age, slow=slow):
                steps = ["recheck", "certificate", "recheck", "routes", "recheck", "recheck", "firewall", "recheck", "watch"]
                steps[watched] = "watch"
                self.assertEqual(self.opening_events(evidence, age=age, slow=slow), steps)

    def test_tls_postcondition_is_required_before_public_firewall_opening(self):
        self.entry, self.old, self.current, self.transition, self.store = fixture.build(
            self.host, mode="edge", instance_id=self.instance, ports=(18010, 18012))
        self.registry["instances"][self.instance] = self.entry
        self.host.owned_write(self.site, listeners._feature_projection(self.entry, self.old.topology, self.old.profile, self.old.resolution.endpoints)["http"])
        evidence = self.start()
        with patch.object(certificates, "verify_network_postcondition") as tls:
            self.seam.open_public(self.host, self.entry, self.current.resolution, evidence)
            tls.assert_called_once_with(self.host, self.entry)
        with patch.object(certificates, "verify_network_postcondition", side_effect=c.DeployError("certificate_effective_renewal", "failed")), \
                patch.object(firewall, "open_runtime") as opening:
            self.withdraw.reset_mock()
            with self.assertRaises(c.DeployError):
                self.seam.open_public(self.host, self.entry, self.current.resolution, evidence)
            opening.assert_not_called()
            self.withdraw.assert_called_once()

    def test_committed_boot_selection_opens_without_validation_permit(self):
        evidence = self.start(committed=True)
        self.assertIs(listeners.feature_open(self.host, self.entry, self.current.resolution, evidence), True)

    def test_rejected_routes_are_restored_before_outer_withdrawal_retries_nginx(self):
        open_routes = edge.open_runtime
        evidence = self.start()
        edge.open_runtime.side_effect = open_routes
        self.withdraw.side_effect = withdraw
        self.retain.side_effect = retain_global_references
        self.references.side_effect = upstream_references
        directory = edge._runtime(self.host, self.instance)
        gate = directory / "http-open.conf"
        stream = directory / "stream-relay.ingress.conf"
        sibling = directory / "stream-relay.ingress@2.conf"
        self.host.owned_write(stream, "# previous stream\n", mode=0o640)
        self.host.owned_write(sibling, "# continuing copy\n")
        def routes():
            return {p.name: (p.read_bytes(), p.stat().st_mode) for p in directory.iterdir()}
        before = routes()
        global_refs = self.host.paths.state / "network/nginx-references.json"
        self.host.owned_write(global_refs, json.dumps({"boot_id": BOOT, "sockets": []}))
        commands = []
        def nginx(args, **kwargs):
            if args[0] != "nginx":
                return self.command(args, **kwargs)
            commands.append(args[1])
            if commands == ["-T", "-t"]:
                self.assertEqual(gate.read_text(), edge.HTTP_GATE)
                self.assertIn("proxy_pass", stream.read_text())
                raise c.DeployError("command_failed", "nginx rejected the candidate")
            self.assertEqual(routes(), before)
            if commands == ["-T", "-t", "-T"]:
                raise c.DeployError("command_failed", "rollback dump unavailable")
            dump = "# configuration file /etc/nginx/nginx.conf:\nhttp { server { location / { proxy_pass http://127.0.0.1:17001; } } }\n"
            return subprocess.CompletedProcess(args, 0, dump, "")
        self.host.run.side_effect = nginx
        self.withdraw.reset_mock()
        with self.assertRaises(c.DeployError) as caught:
            self.seam.open_public(self.host, self.entry, self.current.resolution, evidence)
        self.assertEqual(caught.exception.detail, "rollback dump unavailable")
        self.withdraw.assert_called_once()
        firewall.open_runtime.assert_not_called()
        self.assertEqual(commands, ["-T", "-t", "-T"])
        self.assertEqual(routes(), before)
        self.assertEqual(retained_references(self.host, self.instance), self.current.resolution.endpoints)
        self.assertEqual([s["port"] for s in edge.read_json(global_refs)["sockets"]], [17001])
        edge.prepare_boot(self.host, self.instance)
        self.host.run(["nginx", "-t", "-q"])
        self.assertEqual(commands[-1], "-t")

    def test_dead_operation_owner_refuses_and_withdraws(self):
        evidence = self.start()
        self.host.paths.p("/proc/80/environ").write_bytes(b"INVOCATION_ID=wrong\0")
        self.withdraw.reset_mock()
        with self.assertRaises(c.DeployError):
            self.seam.open_public(self.host, self.entry, self.current.resolution, evidence)
        self.withdraw.assert_called_once()

    def test_live_admitted_helper_blocks_exit_even_if_manager_reports_inactive(self):
        self.start()
        self.running = False
        with self.assertRaises(c.DeployError) as raised:
            self.close()
        self.assertEqual(raised.exception.code, "network_backend_alive")

    def test_failure_during_firewall_open_withdraws_both_owners(self):
        evidence = self.start()
        with patch.object(firewall, "open_runtime", side_effect=c.DeployError("injected", "open failed")), \
                patch.object(firewall, "withdraw") as fw:
            self.withdraw.reset_mock()
            with self.assertRaises(c.DeployError):
                self.seam.open_public(self.host, self.entry, self.current.resolution, evidence)
            fw.assert_called_once()
            self.withdraw.assert_called_once()

    def test_changed_projection_or_foreign_socket_owner_refuses_opening(self):
        evidence = self.start()
        self.sockets.return_value = tuple(replace(s, pids=(999,)) if s.socket.port == 8554 else s for s in self.sockets.return_value)
        with self.assertRaises(c.DeployError):
            self.seam.open_public(self.host, self.entry, self.current.resolution, evidence)
        changed = replace(self.current.resolution, nginx_sha256=DIGEST)
        with self.assertRaises(c.DeployError):
            self.seam.open_public(self.host, self.entry, changed, evidence)


if __name__ == "__main__":
    unittest.main()
