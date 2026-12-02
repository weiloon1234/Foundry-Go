"""Independent cleanup uses durable intent, never a surviving executor stack."""
from contextlib import ExitStack
from dataclasses import replace
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
import uuid
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from contracts import unit_selection_names
import admission
import contracts as c
import feature_lifecycle as lifecycle
import feature_network as network
from host import Host, Paths
import operations
import release
import services
from test_admission import attempt
from test_host_capabilities import INSTANCE, OPERATION, INVOCATION, BOOT, DIGEST, OTHER, closure, selection
from test_services import inventory_fixture


class ExecutorPreparationTests(unittest.TestCase):
    def test_executor_request_preparation_write_prefixes(self):
        from test_feature_recovery import FeatureRecoveryTests
        import test_feature_wiring as wiring
        prepare = operations.prepare
        for action in ('restart', 'recovery'):
            for cut in ('reservation', 'runtime', 'trail', 'owner.json', 'request.json', 'cleanup owner'):
                with self.subTest(action=action, write=cut), ExitStack() as case_scope:
                    case = FeatureRecoveryTests() if action == 'recovery' else wiring.FeatureWiringTests()
                    case.setUp()
                    case_scope.callback(case.doCleanups)
                    if action == 'recovery':
                        registry, entry = case.target()
                        operation = case.journal['intent']['operation_id']
                        with case.host.lock('host'):
                            case.prepare(registry, entry)
                        def submit():
                            with case.host.lock('host'):
                                return lifecycle.activate_recovery(case.host, registry, entry, case.journal)
                    else:
                        case.activate_with_independent_relay()
                        registry, entry = case.host.require_identity(case.project, case.profile)
                        operation = str(uuid.uuid4())
                        def submit():
                            return case.request('restart', operation_id=operation)
                    trail = operations.directory(case.host, operation)
                    observed = {}
                    def interrupted(host, registry, entry, request):
                        observed.update(request)
                        with ExitStack() as hooks:
                            def interrupt(owner, method, label):
                                original = getattr(owner, method)
                                def call(*args, **kwargs):
                                    value = original(*args, **kwargs)
                                    if label(*args, **kwargs) == cut:
                                        raise KeyboardInterrupt
                                    return value
                                hooks.enter_context(patch.object(owner, method, call))
                            interrupt(release, 'record_preparation', lambda *a: 'reservation')
                            interrupt(operations, 'install_runtime', lambda *a: 'runtime')
                            interrupt(admission, 'protected_directory', lambda h, path, *a: 'trail' if path == trail else None)
                            interrupt(operations, 'atomic_json', lambda path, *a, **kw: path.name)
                            interrupt(admission.AdmissionStore, 'cleanup_status', lambda *a: 'cleanup owner')
                            return prepare(host, registry, entry, request)
                    with patch.object(operations, 'prepare', interrupted), self.assertRaises(KeyboardInterrupt):
                        submit()
                    marker = release._operation_path(case.host, entry, operation)
                    identity = c.read_json(marker)
                    with case.host.lock('host'), self.assertRaises(c.DeployError) as changed:
                        prepare(case.host, registry, entry, {**observed, 'action': 'stop'})
                    self.assertEqual('operation_identity', changed.exception.code)
                    self.assertEqual(identity, c.read_json(marker))
                    if cut == 'cleanup owner':
                        # f255e562 refuses both incomplete requests without submitting again.
                        expected = ('recovery_reconciliation', 'Recovery activation is unresolved; inspect its pinned cleanup owner. No startup was repeated.') if action == 'recovery' else (
                            'capability_unavailable', lifecycle.unsupported_detail('interrupted-operation reconciliation'))
                        with patch.object(operations, 'launch') as launch, self.assertRaises(c.DeployError) as retry:
                            submit()
                        self.assertEqual(expected, (retry.exception.code, retry.exception.detail))
                        launch.assert_not_called()
                        self.assertEqual(identity, c.read_json(marker))
                        continue
                    result = submit()
                    self.assertTrue(result.get('version') or result.get('ok'))
                    self.assertEqual('succeeded', c.read_json(marker)['outcome'])


class OperationTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = Host(Paths(Path(temporary.name).resolve()))
        self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), BOOT)
        self.inventory, self.entry, _ = inventory_fixture()
        self.entry["configuration_revision"] = 7
        self.request = {"schema": 1, "operation_id": OPERATION, "action": "restart", "project": {},
                        "profile": self.entry["profile"]}
        self.pin = {"schema": 1, "operation_id": OPERATION, "instance_id": INSTANCE, "boot_id": BOOT,
                    "invocation_id": INVOCATION, "bundle_sha256": DIGEST,
                    "request_sha256": c.canonical_digest(self.request)}
        self.store = admission.AdmissionStore(self.host, INSTANCE)
        self.registry = {"instances": {INSTANCE: self.entry}}
        self.state = {"status": "deploying", "history": [], "last_attempt": attempt(), "current": None, "previous": None}

    def test_submitted_executor_can_still_have_only_a_reserved_owner(self):
        import upgrades
        self.registry["tools"] = {"active_path": "/opt/foundry/test-tools", "bundle_sha256": DIGEST}
        with patch.object(upgrades, "_installed"), patch.object(operations, "install_runtime"):
            with self.host.lock("host"):
                owner = operations.prepare(self.host, self.registry, self.entry, self.request)
            def submitted(args, **kwargs):
                self.assertEqual("systemd-run", args[0])
                # The manager is now waiting. The trampoline has not run yet.
                with self.host.lock("host"):
                    self.assertEqual("reserved", self.store.cleanup_records()[OPERATION]["status"])
                    with self.assertRaises(c.DeployError) as duplicate:
                        operations.prepare(self.host, self.registry, self.entry, self.request)
                    self.assertEqual("operation_identity", duplicate.exception.code)
                raise KeyboardInterrupt
            with patch.object(self.host, "run", side_effect=submitted), self.assertRaises(KeyboardInterrupt):
                operations.launch(self.host, self.request, owner)

    def test_original_waiter_recovers_aged_out_outcome_and_error(self):
        owner = {"bundle_sha256": DIGEST}
        from types import SimpleNamespace
        with patch.object(self.host, "read_registry", return_value=self.registry), patch.object(self.host, "run", return_value=SimpleNamespace(returncode=0)):
            with self.assertRaises(c.DeployError) as missing:
                operations.launch(self.host, self.request, owner)
            self.assertEqual("operation_identity", missing.exception.code)
            release._save_operation(self.host, self.entry, attempt("succeeded", operation=OPERATION))
            self.assertEqual("succeeded", operations.launch(self.host, self.request, owner)["outcome"])
            root = admission.protected_directory(self.host, operations.directory(self.host, OPERATION), 0o700)
            c.atomic_json(root / "owner.json", {**owner, "instance_id": str(uuid.uuid4())})
            c.atomic_json(root / "result.json", {"error": {"code": "other_instance", "detail": "different request"}})
            self.assertEqual("succeeded", operations.launch(self.host, self.request, owner)["outcome"])
            release._save_operation(self.host, self.entry, {**attempt("failed", operation=OPERATION), "error": "fixture_failure"})
            with self.assertRaises(c.DeployError) as failed:
                operations.launch(self.host, self.request, owner)
            self.assertEqual("fixture_failure", failed.exception.code)

    def test_retired_pre_attempt_failure_owns_uuid_and_original_waiter_gets_its_error(self):
        import upgrades
        self.registry["tools"] = {"active_path": "/opt/foundry/test-tools", "bundle_sha256": DIGEST}
        root = operations.directory(self.host, OPERATION)
        with patch.object(upgrades, "_installed"), patch.object(operations, "install_runtime"), \
                patch.object(self.host, "read_registry", return_value=self.registry), \
                patch.object(self.host, "require_identity", return_value=(self.registry, self.entry)), \
                patch.object(self.host, "load_state", return_value={}), \
                patch.object(self.host, "run", return_value=subprocess.CompletedProcess([], 1)):
            owner = operations.prepare(self.host, self.registry, self.entry, self.request)
            marker = c.read_json(release._operation_path(self.host, self.entry, OPERATION))
            self.assertEqual(("prepared", c.canonical_digest(self.request)), (marker["outcome"], marker["request_sha256"]))
            c.atomic_json(root / "result.json", {"error": {"code": "stale_plan", "detail": "Old inputs"}})
            self.assertEqual(0, operations.cleanup(self.host, self.request, self.pin))
            terminal = c.validate_attempt(c.read_json(release._operation_path(self.host, self.entry, OPERATION)))
            self.assertEqual(("failed", "stale_plan", marker["id"]), (terminal["outcome"], terminal["error"], terminal["id"]))
            admission.remove_tree(root)
            (self.store.durable / "cleanup" / (OPERATION + ".json")).unlink()
            for changed in (self.request, {**self.request, "action": "stop"}):
                with self.assertRaises(c.DeployError) as denied:
                    operations.prepare(self.host, self.registry, self.entry, changed)
                self.assertEqual("operation_identity", denied.exception.code)
            with self.assertRaises(c.DeployError) as denied:
                lifecycle.refuse_replayed_operation(self.host, self.entry, OPERATION)
            self.assertEqual("operation_identity", denied.exception.code)
            with self.assertRaises(c.DeployError) as failed:
                operations.launch(self.host, self.request, owner)
            self.assertEqual("stale_plan", failed.exception.code)

    def test_retirement_backfills_pre_upgrade_failure_or_reserves_a_partially_removed_identity(self):
        root = admission.protected_directory(self.host, operations.directory(self.host, OPERATION), 0o700)
        c.atomic_json(root / "request.json", self.request)
        c.atomic_json(root / "result.json", {"error": {"code": "stale_plan", "detail": "Old inputs"}})
        operations.preserve_retired_identity(self.host, self.entry, OPERATION, trail=root)
        receipt = c.validate_attempt(c.read_json(release._operation_path(self.host, self.entry, OPERATION)))
        self.assertEqual("stale_plan", receipt["error"])
        other = str(uuid.uuid4())
        operations.preserve_retired_identity(self.host, self.entry, other)
        with self.assertRaises(c.DeployError) as denied:
            lifecycle.refuse_replayed_operation(self.host, self.entry, other)
        self.assertEqual("operation_identity", denied.exception.code)
    def context(self):
        transition = lifecycle.transition_request(self.entry, self.inventory, OPERATION)
        operations.bind_transition(self.host, self.entry, self.inventory, transition)
        stage = operations.staging(self.host, self.entry, OPERATION)
        admission.protected_directory(self.host, stage / "artifacts", 0o700)
        (stage / "artifacts/unpublished").write_text("retained")
        return stage

    def cleanup_dependencies(self, stack):
        stack.enter_context(patch.object(self.host, "read_registry", return_value=self.registry))
        stack.enter_context(patch.object(self.host, "require_identity", return_value=(self.registry, self.entry)))
        stack.enter_context(patch.object(self.host, "load_state", return_value=self.state))
        stack.enter_context(patch.object(self.host, "save_state"))
        stack.enter_context(patch.object(release, "_save_operation"))

    def test_executor_death_after_open_withdraws_stops_and_blocks_every_later_start(self):
        stage = self.context()
        # Initial-deployment validation intent cannot authorize retry once
        # publication may have begun, even if the executor dies before journaling it.
        root = operations.directory(self.host, OPERATION)
        c.atomic_json(root / "initial-validation.json", {"status": "ready", "current": None, "previous": None,
                      "configuration_revision": 7}, mode=0o600)
        c.atomic_json(root / "validated.json", {"operation_id": OPERATION}, mode=0o600)
        # Simulate death after opening (or after commit but before completion receipt).
        self.state["last_attempt"] = attempt("succeeded")
        self.store.cleanup_status(OPERATION, INVOCATION, "armed")
        events = []
        def withdraw(*args):
            with self.assertRaises(c.DeployError) as raised:
                admission.AdmissionStore(self.host, INSTANCE).require_cleanup_clear(OPERATION)
            self.assertEqual(raised.exception.code, "operation_cleanup_pending")
            events.append("withdraw")
        with ExitStack() as stack:
            self.cleanup_dependencies(stack)
            stack.enter_context(patch.object(network, "withdraw", side_effect=withdraw))
            stack.enter_context(patch.object(lifecycle, "stop_units", side_effect=lambda h, inv, names: events.extend(name.role for name in names)))
            stack.enter_context(patch.object(network, "close", side_effect=lambda *a: (events.append("prove-closed"), c.ClosureEvidence.parse(closure()))[1]))
            self.assertEqual(operations.cleanup(self.host, self.request, self.pin), 0)
        self.assertEqual(events, ["withdraw", "worker", "relay", "http", "prove-closed"])
        self.assertEqual(self.state["last_attempt"]["outcome"], "needs_reconciliation")
        self.assertTrue(stage.exists())
        value = c.read_json(self.store.durable / "cleanup" / (OPERATION + ".json"))
        self.assertEqual(value["status"], "closed")
        with self.assertRaises(c.DeployError):
            admission.AdmissionStore(self.host, INSTANCE).require_cleanup_clear(OPERATION)

    def test_cleanup_attempts_every_unit_even_when_withdrawal_or_exit_proof_fails(self):
        stage = self.context()
        stopped = []
        def stop(host, inventory, names):
            stopped.extend(name.role for name in names)
            if names == inventory.copies("worker"):
                raise c.DeployError("feature_stop_unverified", "synthetic")
        with ExitStack() as stack:
            self.cleanup_dependencies(stack)
            stack.enter_context(patch.object(network, "withdraw", side_effect=c.DeployError("closure", "synthetic")))
            stack.enter_context(patch.object(lifecycle, "stop_units", side_effect=stop))
            proof = stack.enter_context(patch.object(network, "close", return_value=c.ClosureEvidence.parse(closure())))
            self.assertEqual(operations.cleanup(self.host, self.request, self.pin), 1)
        self.assertEqual(stopped, ["worker", "relay", "http"])
        proof.assert_called_once()
        self.assertEqual(c.read_json(self.store.durable / "cleanup" / (OPERATION + ".json"))["status"], "pending")
        self.assertTrue(stage.exists())

    def test_cleanup_requires_empty_cgroup_not_just_a_stopped_main_pid(self):
        group = self.host.paths.p("/sys/fs/cgroup/unit/child")
        group.mkdir(parents=True)
        (group / "cgroup.procs").write_text("23\n")
        observed = "Id=" + self.inventory.units[self.inventory.identity("relay")] + "\nLoadState=loaded\nMainPID=0\nControlPID=0\nControlGroup=/unit\nActiveState=inactive\nJob=0\n"
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess([], 0, observed, "")):
            with self.assertRaises(c.DeployError) as raised:
                lifecycle.stop_units(self.host, self.inventory, self.inventory.copies("relay"))
            self.assertEqual(raised.exception.code, "feature_stop_unverified")
            (group / "cgroup.procs").write_text("")
            lifecycle.stop_units(self.host, self.inventory, self.inventory.copies("relay"))

    def stop_removed_unit(self, *, cleanup=False):
        names = self.inventory.stop_order(self.inventory.units) if cleanup else self.inventory.copies("relay")
        running = {self.inventory.units[name] for name in names}
        stopped = []
        def command(args, **kwargs):
            unit = args[2]
            if args[1] == "stop":
                stopped.append(unit)
                running.discard(unit)
                return subprocess.CompletedProcess(args, 0, "", "")
            self.assertEqual(args[:2], ["systemctl", "show"])
            active = unit in running
            values = {"Id": unit, "LoadState": "not-found", "ActiveState": "active" if active else "inactive",
                      "MainPID": "23" if active else "0", "ControlPID": "0", "Job": "0",
                      "ControlGroup": "/system.slice/" + unit if active else ""}
            return subprocess.CompletedProcess(args, 0, "\n".join(k + "=" + v for k, v in values.items()), "")
        with ExitStack() as stack:
            stack.enter_context(patch.object(self.host, "run", side_effect=command))
            if cleanup:
                self.context()
                self.cleanup_dependencies(stack)
                stack.enter_context(patch.object(network, "withdraw"))
                def prove_closed(*args):
                    self.assertFalse(running)
                    return c.ClosureEvidence.parse(closure())
                stack.enter_context(patch.object(network, "close", side_effect=prove_closed))
                self.assertEqual(operations.cleanup(self.host, self.request, self.pin), 0)
                self.assertEqual(c.read_json(self.store.durable / "cleanup" / (OPERATION + ".json"))["status"], "closed")
            else:
                lifecycle.stop_units(self.host, self.inventory, names)
        self.assertFalse(running)
        self.assertEqual(stopped, [self.inventory.units[name] for name in names])

    def test_stops_active_unit_after_its_file_was_removed(self):
        self.stop_removed_unit()

    def test_independent_cleanup_stops_active_units_with_removed_files(self):
        self.stop_removed_unit(cleanup=True)

    def test_missing_unit_requires_complete_empty_runtime_evidence(self):
        unit = self.inventory.units[self.inventory.identity("relay")]
        empty = {"Id": unit, "LoadState": "not-found", "ActiveState": "inactive", "MainPID": "0",
                 "ControlPID": "0", "ControlGroup": "", "Job": "0"}
        for change in ({"MainPID": "12"}, {"ControlPID": "12"}, {"Job": "12"},
                       {"ControlGroup": "/system.slice/stray.service"}, {"Id": "foreign.service"},
                       {"LoadState": "error"}, {"ControlGroup": None}):
            values = {**empty, **change}
            output = "\n".join(k + "=" + v for k, v in values.items() if v is not None)
            with self.subTest(change=change), patch.object(self.host, "run", return_value=subprocess.CompletedProcess([], 0, output, "")), \
                    self.assertRaises(c.DeployError):
                lifecycle.stop_units(self.host, self.inventory, self.inventory.copies("relay"))
        output = "\n".join(k + "=" + v for k, v in empty.items())
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess([], 0, output, "")) as run:
            lifecycle.stop_units(self.host, self.inventory, self.inventory.copies("relay"))
        self.assertTrue(all(call.args[0][:2] == ["systemctl", "show"] for call in run.call_args_list))

    def test_success_requires_all_durable_completion_records_and_removes_only_its_staging(self):
        stage = self.context()
        other = operations.staging(self.host, self.entry, self.inventory.resolution.id)
        admission.protected_directory(self.host, other, 0o700)
        result = {"ok": True}
        root = operations.directory(self.host, OPERATION)
        c.atomic_json(root / "result.json", result)
        self.state["last_attempt"] = attempt("succeeded")
        self.store.record_operation(self.state["last_attempt"])
        selected = c.DeploymentSelection.parse(selection())
        selected = replace(selected, admission=replace(selected.admission, disposition=c.AdmissionDisposition.COMMITTED))
        self.entry["deployment_selection"] = c.record_document(selected)
        with ExitStack() as stack:
            self.cleanup_dependencies(stack)
            stack.enter_context(patch.object(lifecycle, "load", return_value=(self.store, selected, self.inventory, {})))
            stops = stack.enter_context(patch.object(lifecycle, "stop_units"))
            network_close = stack.enter_context(patch.object(network, "close"))
            self.assertFalse(operations.completion(self.host, self.entry, self.pin))
            c.atomic_json(root / "complete.json", {"schema": 1, "operation_id": OPERATION,
                          "invocation_id": INVOCATION, "result_sha256": c.canonical_digest(result)})
            self.assertTrue(operations.completion(self.host, self.entry, self.pin))
            self.assertEqual(operations.cleanup(self.host, self.request, self.pin), 0)
            stops.assert_not_called()
            network_close.assert_not_called()
            self.store.require_cleanup_clear()
            c.atomic_json(root / "result.json", {"ok": False})
            self.assertFalse(operations.completion(self.host, self.entry, self.pin))
        self.assertFalse(stage.exists())
        self.assertTrue(other.exists())
        self.assertNotIn("releases", stage.relative_to(self.host.paths.opt(self.entry["name"])).parts)

    def test_activation_refuses_without_loaded_pinned_stop_post_owner(self):
        properties = {"Type": "exec", "KillMode": "control-group", "Restart": "no", "Transient": "yes", "DropInPaths": ""}
        for directive, action in (("ExecStart", "operation"), ("ExecStopPost", "operation-cleanup")):
            properties[directive] = "{ path=/usr/bin/python3 ; argv[]=" + " ".join(operations.command(action, OPERATION, DIGEST)) + " ; ignore_errors=no ; }"
        def show(*args, **kwargs):
            return subprocess.CompletedProcess([], 0, "\n".join(k + "=" + v for k, v in properties.items()), "")
        with patch.dict(os.environ, INVOCATION_ID=INVOCATION), patch.object(admission, "boot_id", return_value=BOOT), \
                patch.object(self.host, "run", side_effect=show):
            operations.verify_executor(self.host, self.request, self.pin)
            properties["ExecStopPost"] = properties["ExecStopPost"].replace(DIGEST, OTHER)
            with self.assertRaises(c.DeployError) as raised:
                operations.verify_executor(self.host, self.request, self.pin)
            self.assertEqual(raised.exception.code, "capability_unavailable")
            with self.assertRaises(c.DeployError):
                operations.verify_executor(self.host, self.request, None)

    def test_operation_request_installs_cleanup_in_the_same_unit_and_bundle(self):
        root = operations.directory(self.host, OPERATION)
        def prepare(*args):
            admission.protected_directory(self.host, root, 0o700)
            c.atomic_json(root / "owner.json", self.pin)
            return self.pin
        def run(argv, **kwargs):
            self.assertEqual(argv[0], "systemd-run")
            expected = "--property=ExecStopPost=" + services.command_line(operations.command("operation-cleanup", OPERATION, DIGEST))
            self.assertIn(expected, argv)
            self.assertEqual(argv[-6:], operations.command("operation", OPERATION, DIGEST))
            c.atomic_json(root / "result.json", {"ok": True})
            return subprocess.CompletedProcess(argv, 0, "", "")
        with patch.object(self.host, "require_identity", return_value=(self.registry, self.entry)), \
                patch.object(network, "capability"), patch.object(operations, "prepare", side_effect=prepare), \
                patch.object(self.host, "run", side_effect=run):
            self.assertEqual(lifecycle.request_operation(self.host, "restart", {}, self.entry["profile"], operation_id=OPERATION), {"ok": True})

    def test_fixed_runtime_cleanup_keeps_original_invocation_pin_when_tools_change(self):
        source = Path(__file__).resolve().parents[1] / "server/runtime_v1.py"
        spec = importlib.util.spec_from_file_location("operation_runtime_test", source)
        runtime = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(runtime)
        root = operations.directory(self.host, OPERATION)
        admission.protected_directory(self.host, root, 0o700)
        owner = {k: v for k, v in self.pin.items() if k not in ("boot_id", "invocation_id")}
        c.atomic_json(root / "owner.json", owner)
        c.atomic_json(root / "request.json", self.request)
        def proc(path, *args, **kwargs):
            return BOOT if path.name == "boot_id" else "0::/system.slice/foundry-operation-" + OPERATION + ".service\n"
        with patch.object(runtime, "STATE", self.store.durable.parent), \
                patch.object(runtime, "PINS", self.host.paths.p("/run/pins")), \
                patch.object(runtime, "owned", side_effect=lambda p: p), patch.object(runtime.os, "fchown"), \
                patch.object(runtime.os, "geteuid", return_value=0), patch.dict(os.environ, INVOCATION_ID=INVOCATION), \
                patch.object(Path, "read_text", proc):
            first = runtime.operation_pin("operation", OPERATION, DIGEST)
            # The helper passed on a later phase may have changed, but its import
            # must still come from the first invocation's immutable bundle.
            second = runtime.operation_pin("operation-cleanup", OPERATION, OTHER)
        self.assertEqual(first, self.pin)
        self.assertEqual(second, first)

    def test_unreviewed_activation_refuses_before_owner_staging_or_host_effects(self):
        previous = self.inventory.deployment.release
        current = "20261114T000000Z-abcdef12"
        self.state.update(current={"version": current}, previous={"version": previous}, last_attempt=None)
        archive = self.host.paths.root / "archive"
        archive.write_text("header fixture")
        def inspect(host, path, destination, entry, checksum, *, manifest_check):
            self.assertIsNone(destination)
            manifest_check({"version": previous})
        with patch.object(self.host, "require_identity", return_value=(self.registry, self.entry)), \
                patch.object(self.host, "load_state", return_value=self.state), patch.object(network, "capability"), \
                patch.object(release, "unpack_archive", side_effect=inspect), \
                patch.object(operations, "prepare") as prepare, patch.object(self.host, "run") as run:
            with self.assertRaises(c.DeployError) as raised:
                lifecycle.request_operation(self.host, "activate", {}, self.entry["profile"], operation_id=OPERATION,
                                            archive=str(archive), archive_sha256=DIGEST)
            self.assertEqual(raised.exception.code, "release_plan_required")
            prepare.assert_not_called()
            run.assert_not_called()
        self.assertFalse(operations.directory(self.host, OPERATION).exists())
        self.assertFalse(operations.staging(self.host, self.entry, OPERATION).exists())

    def test_boot_refuses_opening_when_a_prerequisite_becomes_unhealthy(self):
        selected = c.DeploymentSelection.parse(selection())
        selected = replace(selected, enabled_roles=tuple(self.inventory.roles),
                           admission=replace(selected.admission, disposition=c.AdmissionDisposition.COMMITTED))
        self.store._write(self.store.runtime / "boot.json", c.ClosureEvidence.parse(closure()))
        with patch.object(admission.AdmissionStore, "_selection", return_value=(selected, self.inventory.resolution)), \
                patch.object(admission.AdmissionStore, "_completed"), patch.object(self.host, "run") as commands, \
                patch.object(services, "enabled_units", return_value=tuple(self.inventory.units)), \
                patch.object(services, "wait_ready_set", return_value=False) as whole, \
                patch.object(network, "open_public") as opening:
            with self.assertRaises(c.DeployError) as raised:
                lifecycle.open_boot(self.host, self.entry, self.inventory)
            self.assertEqual(raised.exception.code, "readiness_failed")
            opening.assert_not_called()
            self.assertEqual(unit_selection_names(whole.call_args.args[2]), selected.enabled_roles)
            commands.assert_not_called()


class HistoryTriggerTests(unittest.TestCase):
    """The one request-side trigger of operation history cleanup, with the real store and the real fold."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = Host(Paths(Path(temporary.name).resolve()))
        self.inventory, self.entry, _ = inventory_fixture()
        self.entry["configuration_revision"] = 7
        self.store = admission.AdmissionStore(self.host, INSTANCE)
        self.state = {"status": "healthy", "history": [], "last_attempt": None, "current": None, "previous": None}
        self.registry = {"instances": {INSTANCE: self.entry}}
        for patcher in (patch.object(self.host, "load_state", return_value=self.state),
                        patch.object(self.host, "read_registry", return_value=self.registry)):
            patcher.start()
            self.addCleanup(patcher.stop)

    def release_name(self, number):
        return "20261113T0000%02dZ-abcdef12" % number

    def seed(self, count, started=lambda number: "2027-01-01T00:%02d:%02dZ" % divmod(number, 60)):
        for number in range(1, count + 1):
            operation = str(uuid.UUID(int=10_000 + number, version=4))
            self.store.record_operation({**attempt("succeeded", operation=operation), "started_at": started(number),
                                         "release": self.release_name(number)})
            self.store.cleanup_status(operation, format(number, "032x"), "complete")
            root = admission.protected_directory(self.host, operations.directory(self.host, operation), 0o700)
            c.atomic_json(root / "owner.json", {"instance_id": INSTANCE})

    def trigger(self, keep=()):
        with self.host.lock("host"):
            capture = io.StringIO()
            with patch.object(admission.sys, "stderr", capture):
                lifecycle.compact_history(self.host, self.entry, keep)
        return capture.getvalue()

    def test_the_trigger_needs_the_caller_held_host_lock(self):
        with self.assertRaises(c.DeployError) as raised:
            lifecycle.compact_history(self.host, self.entry, ())
        self.assertEqual("operation_locked", raised.exception.code)

    def test_the_pass_folds_the_releases_of_removed_journals_into_the_selection_history_first(self):
        self.seed(60)
        self.trigger()
        recorded = json.loads((self.store.durable / "selected-releases.json").read_text())
        self.assertEqual([self.release_name(n) for n in range(1, 11)], recorded)
        self.assertEqual(50, len(self.store._operations()))

    def test_the_fold_united_with_the_recorded_file_never_truncates_and_refuses_above_its_bound(self):
        bound = lifecycle.MAX_SELECTED_RELEASES
        versions = ["%08dT000000Z-abcdef12" % n for n in range(bound)]
        lifecycle.record_selection_versions(self.host, self.entry, versions)
        path = self.store.durable / "selected-releases.json"
        before = path.read_bytes()
        lifecycle.record_selection_versions(self.host, self.entry, versions[:5])
        self.assertEqual(before, path.read_bytes())
        with self.assertRaises(c.DeployError) as raised:
            lifecycle.record_selection_versions(self.host, self.entry, ["99999999T000000Z-abcdef12"])
        self.assertEqual("release_history", raised.exception.code)
        self.assertEqual(before, path.read_bytes())
        with self.assertRaises(c.DeployError):
            lifecycle.record_selection_versions(self.host, self.entry, ["not-a-version"])

    def test_record_selection_writes_through_the_one_owner(self):
        with patch.object(lifecycle, "record_selection_versions") as owner:
            lifecycle.record_selection(self.host, self.entry, self.state, self.release_name(1))
        owner.assert_called_once_with(self.host, self.entry, {self.release_name(1)})

    def test_no_failure_of_the_pass_fails_the_trigger_and_each_leaves_a_fixed_reason(self):
        for label, reason, patcher in (
                ("busy lock", "coordination_busy", patch.object(admission.AdmissionStore, "_lock", side_effect=c.DeployError("admission_busy", "x"))),
                ("disk", "filesystem_error", patch.object(admission, "remove_tree", side_effect=OSError("disk"))),
                ("fold", "evidence_refused", patch.object(lifecycle, "record_selection_versions", side_effect=c.DeployError("release_history", "x"))),
                ("state", "evidence_refused", patch.object(self.host, "load_state", side_effect=c.DeployError("invalid_state", "x")))):
            with self.subTest(label):
                self.seed(60)
                with patcher:
                    written = self.trigger()
                self.assertEqual(reason, self.store.history_reason())
                self.assertEqual(1, written.count("admission_history_incomplete"))
                self.assertNotIn(str(self.host.paths.root), written)
        self.seed(60)
        self.assertEqual(60, len(self.store._operations()))
        self.trigger()
        self.assertIsNone(self.store.history_reason())
        self.assertEqual(50, len(self.store._operations()))

    def test_the_requested_id_is_kept_by_the_trigger(self):
        self.seed(60)
        requested = str(uuid.UUID(int=10_001, version=4))
        self.trigger({requested})
        self.assertIn(requested, self.store._operations())
        self.assertNotIn(str(uuid.UUID(int=10_002, version=4)), self.store._operations())

    def test_an_operation_id_with_a_permanent_record_and_no_trail_is_refused_and_every_other_case_passes(self):
        operation = str(uuid.UUID(int=10_001, version=4))
        refuse = lambda: lifecycle.refuse_replayed_operation(self.host, self.entry, operation)
        refuse()
        release._save_operation(self.host, self.entry, {**attempt("succeeded", operation=operation)})
        with self.assertRaises(c.DeployError) as raised:
            refuse()
        self.assertEqual("operation_identity", raised.exception.code)
        self.assertIn("use a new operation UUID", raised.exception.detail)
        trail = admission.protected_directory(self.host, operations.directory(self.host, operation), 0o700)
        c.atomic_json(trail / "result.json", {"ok": True})
        with self.assertRaises(c.DeployError) as raised:
            refuse()
        self.assertEqual("operation_identity", raised.exception.code)
        self.assertFalse((trail / "request.json").exists())
        c.atomic_json(trail / "request.json", {"operation_id": operation, "profile": self.entry["profile"]})
        refuse()
        self.assertIsNone(lifecycle.refuse_replayed_operation(self.host, self.entry, str(uuid.UUID(int=10_002, version=4))))
